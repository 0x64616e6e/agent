package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"9fans.net/go/plan9"
)

var (
	errPerm    = errors.New("permission denied")
	errNoFile  = errors.New("file does not exist")
	errTooLong = errors.New("message is too long")
)

// kind says which file a node is.
type kind int

const (
	kRoot kind = iota
	kClone
	kModels
	kConv // a conversation's folder; the files below are in it
	kCtl
	kSystem
	kPrompt
	kReply
	kLog
	kUsage
	kTools
	kCalls   // the call folder
	kCall    // one call's folder; the files below are in it
	kName    // the tool it wants
	kArgs    // the arg folder
	kArg     // one argument
	kApprove // write yes or no; reading waits for that
	kWeb     // what a search or fetch found
	kResult
)

type entry struct {
	name string
	kind kind
	perm plan9.Perm
}

var rootFiles = []entry{
	{"clone", kClone, 0444},
	{"models", kModels, 0444},
}

var convFiles = []entry{
	{"ctl", kCtl, 0600},
	{"system", kSystem, 0600},
	{"tools", kTools, 0600},
	{"prompt", kPrompt, 0200},
	{"reply", kReply, 0400},
	{"log", kLog, 0400},
	{"usage", kUsage, 0400},
	{"call", kCalls, plan9.DMDIR | 0500},
}

var callFiles = []entry{
	{"name", kName, 0400},
	{"arg", kArgs, plan9.DMDIR | 0500},
	{"approve", kApprove, 0600},
	{"result", kResult, 0200},
	{"web", kWeb, 0400},
}

// FS is the whole tree.
type FS struct {
	owner string
	start time.Time

	mu    sync.Mutex
	next  int
	convs map[int]*Conv
}

func newFS(owner string) *FS {
	return &FS{owner: owner, start: time.Now(), convs: map[int]*Conv{}}
}

// node is one file or folder: an entry, and the conversation and call it's in.
type node struct {
	entry
	conv *Conv
	call *call
	arg  int
}

func (fs *FS) root() node { return node{entry: entry{"/", kRoot, plan9.DMDIR | 0555}} }

func convNode(c *Conv) node {
	return node{entry: entry{strconv.Itoa(c.id), kConv, plan9.DMDIR | 0500}, conv: c}
}

func callNode(c *Conv, k *call) node {
	return node{entry: entry{strconv.Itoa(k.n), kCall, plan9.DMDIR | 0500}, conv: c, call: k}
}

func (n node) isDir() bool { return n.perm&plan9.DMDIR != 0 }

func (n node) qid() plan9.Qid {
	// The path must be different for every file: kind, argument, call,
	// conversation.
	q := plan9.Qid{Path: uint64(n.kind) | uint64(n.arg)<<8}
	if n.call != nil {
		q.Path |= uint64(n.call.n+1) << 16
	}
	if n.conv != nil {
		q.Path |= uint64(n.conv.id+1) << 40
	}
	if n.isDir() {
		q.Type = plan9.QTDIR
	}
	return q
}

// children lists a folder.
func (fs *FS) children(n node) []node {
	var out []node
	switch n.kind {
	case kRoot:
		for _, e := range rootFiles {
			out = append(out, node{entry: e})
		}
		fs.mu.Lock()
		defer fs.mu.Unlock()
		first := len(out)
		for _, c := range fs.convs {
			out = append(out, convNode(c))
		}
		sort.Slice(out[first:], func(i, j int) bool {
			return out[first+i].conv.id < out[first+j].conv.id
		})
	case kConv:
		for _, e := range convFiles {
			out = append(out, node{entry: e, conv: n.conv})
		}
	case kCalls:
		n.conv.mu.Lock()
		defer n.conv.mu.Unlock()
		for _, k := range n.conv.calls {
			out = append(out, callNode(n.conv, k))
		}
	case kCall:
		for _, e := range callFiles {
			out = append(out, node{entry: e, conv: n.conv, call: n.call})
		}
	case kArgs:
		for i, a := range n.call.args {
			out = append(out, node{entry{a.name, kArg, 0400}, n.conv, n.call, i})
		}
	}
	return out
}

func (fs *FS) walk(n node, name string) (node, error) {
	if name == ".." {
		switch {
		case n.kind == kArg:
			return node{entry: callFiles[1], conv: n.conv, call: n.call}, nil
		case n.kind == kCall:
			return node{entry: convFiles[len(convFiles)-1], conv: n.conv}, nil
		case n.call != nil:
			return callNode(n.conv, n.call), nil
		case n.conv != nil && n.kind != kConv:
			return convNode(n.conv), nil
		}
		return fs.root(), nil
	}
	for _, c := range fs.children(n) {
		if c.name == name {
			return c, nil
		}
	}
	return n, errNoFile
}

func (fs *FS) stat(n node) plan9.Dir {
	d := plan9.Dir{
		Name: n.name, Qid: n.qid(), Mode: n.perm,
		Uid: fs.owner, Gid: fs.owner, Muid: fs.owner,
		Atime: uint32(time.Now().Unix()), Mtime: uint32(fs.start.Unix()),
	}
	// Real lengths where programs rely on them: tail for log, >> for system.
	if b := n.bytes(); b != nil {
		n.conv.mu.Lock()
		d.Length = uint64(len(*b))
		n.conv.mu.Unlock()
	}
	return d
}

// bytes is where a node's content is kept, for those that are just that.
func (n node) bytes() *[]byte {
	switch n.kind {
	case kLog:
		return &n.conv.log
	case kSystem:
		return &n.conv.system
	case kTools:
		return &n.conv.tools
	}
	return nil
}

// file is an open file: a node, plus what this particular open has going on.
type file struct {
	fs   *FS
	node node

	mu      sync.Mutex
	content []byte // clone, models, ctl, usage, name, arg: fixed when opened
	message []byte // prompt: what has been written so far
	result  clip   // result: the same
	turn    *turn  // reply: the answer being read
	waited  bool   // reply: turn has been looked up; web: the request was made
	err     error  // web: how that went wrong
	dir     [][]byte
	dirOff  uint64
}

// open checks the mode and does what opening means for this file.
func (fs *FS) open(n node, mode uint8) (*file, error) {
	if mode&^(3|plan9.OTRUNC|plan9.OCEXEC) != 0 {
		return nil, errPerm
	}
	rw := mode & 3
	reads := rw != plan9.OWRITE
	writes := rw == plan9.OWRITE || rw == plan9.ORDWR || mode&plan9.OTRUNC != 0
	if rw == plan9.OEXEC && !n.isDir() ||
		writes && (n.isDir() || n.perm&0200 == 0) ||
		reads && n.perm&0400 == 0 {
		return nil, errPerm
	}
	f := &file{fs: fs, node: n}
	switch n.kind {
	case kRoot, kConv, kCalls, kCall, kArgs:
		for _, c := range fs.children(n) {
			d := fs.stat(c)
			b, err := d.Bytes()
			if err != nil {
				return nil, err
			}
			f.dir = append(f.dir, b)
		}
	case kClone:
		fs.mu.Lock()
		c := newConv(fs.next)
		fs.convs[c.id] = c
		fs.next++ // numbers aren't reused, so an old script can't hit a new conversation
		fs.mu.Unlock()
		f.content = fmt.Appendf(nil, "%d\n", c.id)
	case kModels:
		for _, m := range models {
			f.content = fmt.Appendf(f.content, "%-15s %s\n", m.name, m.about)
		}
	case kCtl:
		f.content = []byte(n.conv.settings())
	case kUsage:
		f.content = []byte(n.conv.usage())
	case kName:
		f.content = []byte(n.call.Name + "\n")
	case kArg:
		f.content = []byte(n.call.args[n.arg].text)
	case kSystem, kTools:
		if mode&plan9.OTRUNC != 0 {
			n.conv.mu.Lock()
			*n.bytes() = nil
			n.conv.mu.Unlock()
		}
	case kWeb:
		if err := n.conv.openWeb(n.call); err != nil {
			return nil, err
		}
	case kResult:
		if err := n.conv.openResult(n.call); err != nil {
			return nil, err
		}
	case kPrompt:
		if err := n.conv.openPrompt(); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// blocks reports whether read may have to wait.
func (f *file) blocks() bool {
	return f.node.kind == kReply || f.node.kind == kApprove || f.node.kind == kWeb
}

func (f *file) read(ctx context.Context, off uint64, n int) ([]byte, error) {
	if f.node.kind == kReply {
		return f.readReply(ctx, off, n)
	}
	if f.node.kind == kApprove {
		s, err := f.node.conv.decision(ctx, f.node.call)
		return slice([]byte(s), int(off), n), err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.node.kind == kWeb && !f.waited {
		k := f.node.call
		s, err := lookUp(ctx, k.Name, k.args[0].text)
		f.waited, f.content, f.err = true, []byte(s), err
	}
	if f.err != nil {
		return nil, f.err
	}
	c := f.node.conv
	switch f.node.kind {
	case kRoot, kConv, kCalls, kCall, kArgs:
		return f.readDir(off, n)
	case kLog, kSystem, kTools:
		c.mu.Lock()
		defer c.mu.Unlock()
		return slice(*f.node.bytes(), int(off), n), nil
	}
	return slice(f.content, int(off), n), nil
}

// readReply may wait a long time, so it holds no lock while it does. The
// first read settles which answer this open is about.
func (f *file) readReply(ctx context.Context, off uint64, n int) ([]byte, error) {
	f.mu.Lock()
	t, waited := f.turn, f.waited
	f.mu.Unlock()
	if !waited {
		var err error
		if t, err = f.node.conv.waitTurn(ctx); err != nil {
			return nil, err
		}
		f.mu.Lock()
		if f.waited {
			t = f.turn // another read of this open settled it first
		}
		f.turn, f.waited = t, true
		f.mu.Unlock()
	}
	if t == nil {
		return nil, nil // nothing has been asked yet
	}
	return f.node.conv.readTurn(ctx, t, int(off), n)
}

// readDir returns whole entries only, as 9P requires.
func (f *file) readDir(off uint64, n int) ([]byte, error) {
	var out []byte
	var pos uint64
	if off != 0 && off != f.dirOff {
		return nil, errors.New("bad offset in directory read")
	}
	for _, e := range f.dir {
		if pos >= off {
			if len(out)+len(e) > n {
				break
			}
			out = append(out, e...)
		}
		pos += uint64(len(e))
	}
	f.dirOff = off + uint64(len(out))
	return out, nil
}

func (f *file) write(off uint64, b []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.node.conv
	switch f.node.kind {
	case kPrompt:
		if len(f.message)+len(b) > maxPrompt {
			f.message = nil // don't send half of it
			return errTooLong
		}
		f.message = append(f.message, b...)
		return nil
	case kSystem, kTools:
		if off > maxPrompt || off+uint64(len(b)) > maxPrompt {
			return errTooLong
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		p := f.node.bytes()
		if end := int(off) + len(b); end > len(*p) {
			*p = append(*p, make([]byte, end-len(*p))...)
		}
		copy((*p)[off:], b)
		return nil
	case kApprove:
		return c.decide(f.node.call, string(b))
	case kResult:
		f.result.add(b)
		return nil
	case kCtl:
		for _, line := range strings.Split(string(b), "\n") {
			remove, err := c.command(line)
			if err != nil {
				return err
			}
			if remove {
				f.fs.mu.Lock()
				delete(f.fs.convs, c.id)
				f.fs.mu.Unlock()
			}
		}
		return nil
	}
	return errPerm
}

// close is the end of this open. For prompt and result, it's what sends
// them, unless the client vanished partway through writing it.
func (f *file) close(hungup bool) {
	if f.node.kind == kPrompt {
		f.mu.Lock()
		defer f.mu.Unlock()
		if hungup {
			f.message = nil
		}
		f.node.conv.closePrompt(f.message)
	}
	if f.node.kind == kResult {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.node.conv.closeResult(f.node.call, f.result.String(), hungup)
	}
}
