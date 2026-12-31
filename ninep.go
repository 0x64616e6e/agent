package main

import (
	"context"
	"errors"
	"io"
	"sync"

	"9fans.net/go/plan9"
)

// This file speaks 9P, the protocol behind every Plan 9 file server. The
// kernel turns open, read and write on /mnt/llm into messages; each one
// gets a reply with the same tag. A fid is the client's number for a file
// it is holding.

const maxMsg = 64<<10 + plan9.IOHDRSZ

type fid struct {
	node node
	file *file // nil until opened
}

type conn struct {
	fs  *FS
	rwc io.ReadWriteCloser
	wmu sync.Mutex // one reply on the wire at a time

	msize uint32
	fids  map[uint32]*fid

	mu      sync.Mutex
	waiting map[uint16]*pending // reads that are blocked
}

type pending struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// serve answers one client until it hangs up.
func (fs *FS) serve(rwc io.ReadWriteCloser) error {
	c := &conn{fs: fs, rwc: rwc, msize: maxMsg, fids: map[uint32]*fid{}, waiting: map[uint16]*pending{}}
	defer c.reset()
	defer rwc.Close()
	for {
		t, err := plan9.ReadFcall(rwc)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		c.handle(t)
	}
}

// reset forgets every fid, as a new session or a hangup requires.
func (c *conn) reset() {
	c.mu.Lock()
	for _, p := range c.waiting {
		p.cancel()
	}
	c.mu.Unlock()
	for _, f := range c.fids {
		if f.file != nil {
			f.file.close(true)
		}
	}
	c.fids = map[uint32]*fid{}
}

func (c *conn) reply(t, r *plan9.Fcall, err error) {
	if err != nil {
		r = &plan9.Fcall{Type: plan9.Rerror, Ename: err.Error()}
	} else {
		r.Type = t.Type + 1 // each reply's number follows its request's
	}
	r.Tag = t.Tag
	c.wmu.Lock()
	defer c.wmu.Unlock()
	plan9.WriteFcall(c.rwc, r) // a dead client shows up in the next read
}

// handle answers one message. All are quick and handled in order, except
// reads that may wait and the flushes that cancel them.
func (c *conn) handle(t *plan9.Fcall) {
	switch t.Type {
	case plan9.Tread:
		f := c.fids[t.Fid]
		if f == nil || f.file == nil {
			c.reply(t, nil, errors.New("file is not open"))
			return
		}
		n := int(min(t.Count, c.msize-plan9.IOHDRSZ))
		if !f.file.blocks() {
			b, err := f.file.read(context.Background(), t.Offset, n)
			c.reply(t, &plan9.Fcall{Count: uint32(len(b)), Data: b}, err)
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		p := &pending{cancel, make(chan struct{})}
		c.mu.Lock()
		c.waiting[t.Tag] = p
		c.mu.Unlock()
		go func() {
			b, err := f.file.read(ctx, t.Offset, n)
			cancel()
			c.mu.Lock()
			delete(c.waiting, t.Tag)
			c.mu.Unlock()
			c.reply(t, &plan9.Fcall{Count: uint32(len(b)), Data: b}, err)
			close(p.done)
		}()
	case plan9.Tflush: // the reader was interrupted
		c.mu.Lock()
		p := c.waiting[t.Oldtag]
		c.mu.Unlock()
		if p != nil {
			p.cancel()
			<-p.done
		}
		c.reply(t, &plan9.Fcall{}, nil)
	default:
		r, err := c.simple(t)
		c.reply(t, r, err)
	}
}

func (c *conn) simple(t *plan9.Fcall) (*plan9.Fcall, error) {
	r := &plan9.Fcall{}
	switch t.Type {
	case plan9.Tversion:
		c.reset()
		if t.Msize < 256 {
			return nil, errors.New("message size is too small")
		}
		c.msize = min(t.Msize, maxMsg)
		r.Msize, r.Version = c.msize, "9P2000"
		if len(t.Version) < 6 || t.Version[:6] != "9P2000" {
			r.Version = "unknown"
		}
		return r, nil
	case plan9.Tauth:
		return nil, errors.New("no authentication needed")
	case plan9.Tattach:
		if c.fids[t.Fid] != nil {
			return nil, errors.New("fid is in use")
		}
		if t.Aname != "" {
			return nil, errors.New("no such tree")
		}
		f := &fid{node: c.fs.root()}
		c.fids[t.Fid] = f
		r.Qid = f.node.qid()
		return r, nil
	}

	f := c.fids[t.Fid]
	if f == nil {
		return nil, errors.New("unknown fid")
	}
	switch t.Type {
	case plan9.Twalk:
		if f.file != nil {
			return nil, errors.New("file is already open")
		}
		if t.Newfid != t.Fid && c.fids[t.Newfid] != nil {
			return nil, errors.New("fid is in use")
		}
		n := f.node
		for i, name := range t.Wname {
			next, err := c.fs.walk(n, name)
			if err != nil {
				if i == 0 {
					return nil, err
				}
				return r, nil // got part of the way: say how far
			}
			n = next
			r.Wqid = append(r.Wqid, n.qid())
		}
		c.fids[t.Newfid] = &fid{node: n}
	case plan9.Topen:
		if f.file != nil {
			return nil, errors.New("file is already open")
		}
		file, err := c.fs.open(f.node, t.Mode)
		if err != nil {
			return nil, err
		}
		f.file = file
		r.Qid, r.Iounit = f.node.qid(), c.msize-plan9.IOHDRSZ
	case plan9.Twrite:
		if f.file == nil {
			return nil, errors.New("file is not open")
		}
		if err := f.file.write(t.Offset, t.Data); err != nil {
			return nil, err
		}
		r.Count = uint32(len(t.Data))
	case plan9.Tclunk, plan9.Tremove:
		delete(c.fids, t.Fid)
		if f.file != nil {
			f.file.close(false)
		}
		if t.Type == plan9.Tremove {
			return nil, errPerm
		}
	case plan9.Tstat:
		d := c.fs.stat(f.node)
		b, err := d.Bytes()
		if err != nil {
			return nil, err
		}
		r.Stat = b
	default: // create and wstat
		return nil, errPerm
	}
	return r, nil
}
