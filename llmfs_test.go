//go:build !plan9

package main

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"9fans.net/go/plan9"
	"9fans.net/go/plan9/client"
)

// gated is a model the tests drive by hand.
type gated struct{ say chan string }

func (g gated) Answer(ctx context.Context, r Request, emit func(string)) (Answer, error) {
	for {
		select {
		case <-ctx.Done():
			return Answer{Usage: Usage{In: 1}}, ctx.Err()
		case s, ok := <-g.say:
			if !ok {
				return Answer{Usage: Usage{In: 1, Out: 1}}, nil
			}
			emit(s)
		}
	}
}

// echo answers with exactly what it was given.
type echo struct{}

func (echo) Answer(_ context.Context, r Request, emit func(string)) (Answer, error) {
	s := "system=" + r.System
	for _, m := range r.Messages {
		s += "|" + m.Role + ":" + m.Text
	}
	emit(s)
	return Answer{Usage: Usage{In: 10, Out: 5}}, nil
}

type tree struct {
	t *testing.T
	*client.Fsys
	srv *FS
}

func mount(t *testing.T) tree {
	t.Helper()
	saved := models
	models = append(models[:len(models):len(models)], models[0])
	models[len(models)-1].name, models[len(models)-1].m = "echo", echo{}
	srv := newFS("glenda")
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() { srv.serve(b); close(done) }()
	cn, err := client.NewConn(a)
	if err != nil {
		t.Fatal(err)
	}
	fsys, err := cn.Attach(nil, "glenda", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close(); <-done; models = saved })
	return tree{t, fsys, srv}
}

func (tr tree) try(name string) (string, error) {
	f, err := tr.Open(name, plan9.OREAD)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	return string(b), err
}

func (tr tree) cat(name string) string {
	tr.t.Helper()
	s, err := tr.try(name)
	if err != nil {
		tr.t.Fatalf("cat %s: %v", name, err)
	}
	return s
}

func (tr tree) put(name, s string) error {
	f, err := tr.Open(name, plan9.OWRITE|plan9.OTRUNC)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write([]byte(s))
	return err
}

func (tr tree) echo(name, s string) {
	tr.t.Helper()
	if err := tr.put(name, s); err != nil {
		tr.t.Fatalf("echo >%s: %v", name, err)
	}
}

func has(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Errorf("got %q, want it to contain %q", got, want)
	}
}

func fails(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("got error %v, want %q", err, want)
	}
}

func same(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// useGated puts a hand-driven model on conversation n.
func (tr tree) useGated(n int) gated {
	g := gated{make(chan string)}
	i := len(models) - 1
	models = append(models[:i+1:i+1], models[i])
	models[i+1].name, models[i+1].m = "gated", g
	c := tr.srv.convs[n]
	c.mu.Lock()
	c.model = "gated"
	c.mu.Unlock()
	return g
}

func TestChat(t *testing.T) {
	tr := mount(t)
	same(t, tr.cat("clone"), "0\n")
	same(t, tr.cat("clone"), "1\n")
	same(t, tr.cat("0/reply"), "") // nothing asked: ends at once
	tr.echo("0/ctl", "model echo\n")
	tr.echo("0/system", "be brief")
	tr.echo("0/prompt", "one")
	same(t, tr.cat("0/reply"), "system=be brief|user:one\n")
	tr.echo("0/prompt", "two\n")
	same(t, tr.cat("0/reply"), "system=be brief|user:one|assistant:system=be brief|user:one|user:two\n")
	same(t, tr.cat("0/usage"), "in 20\nout 10\ntotal 30\n")
	same(t, tr.cat("1/log"), "") // conversations are separate
	has(t, tr.cat("models"), "fake-slow")
}

// A long message arrives as many writes and must be sent as one.
func TestLongPrompt(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	tr.echo("0/ctl", "model echo")
	long := strings.Repeat("0123456789abcde\n", 20000) // 320 kB
	tr.echo("0/prompt", long)
	same(t, tr.cat("0/reply"), "system=|user:"+long)
}

func TestReplyArrivesInPieces(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	g := tr.useGated(0)
	tr.echo("0/prompt", "hi")
	f, err := tr.Open("0/reply", plan9.OREAD)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 100)
	for _, s := range []string{"Hel", "lo\n"} {
		g.say <- s
		n, err := f.Read(b)
		if err != nil || string(b[:n]) != s {
			t.Fatalf("read %q, %v; want %q", b[:n], err, s)
		}
	}
	has(t, tr.cat("0/ctl"), "state answering")
	fails(t, tr.put("0/prompt", "again"), "busy")
	has(t, tr.cat("0/log"), "assistant\n\tHello")
	close(g.say)
	if n, err := f.Read(b); n != 0 || err != io.EOF {
		t.Fatalf("at the end: %d, %v", n, err)
	}
	has(t, tr.cat("0/ctl"), "state idle")
}

// reply must not show the previous answer while a new prompt is being written.
func TestReplyWaitsForPrompt(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	tr.echo("0/ctl", "model echo")
	tr.echo("0/prompt", "old")
	tr.cat("0/reply")
	p, err := tr.Open("0/prompt", plan9.OWRITE)
	if err != nil {
		t.Fatal(err)
	}
	fails(t, tr.put("0/prompt", "me too"), "already open")
	got := make(chan string)
	go func() { s, _ := tr.try("0/reply"); got <- s }()
	select {
	case s := <-got:
		t.Fatalf("didn't wait: %q", s)
	case <-time.After(100 * time.Millisecond):
	}
	p.Write([]byte("new"))
	p.Close()
	has(t, <-got, "user:new")
}

func TestStopKeepsWhatCame(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	g := tr.useGated(0)
	tr.echo("0/prompt", "hi")
	g.say <- "partial"
	tr.echo("0/ctl", "stop")
	same(t, tr.cat("0/reply"), "partial\n")
	has(t, tr.cat("0/log"), "stopped\n")
	tr.echo("0/ctl", "model echo")
	tr.echo("0/prompt", "next")
	has(t, tr.cat("0/reply"), "user:hi|assistant:partial|user:next")
}

func TestModelError(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	tr.echo("0/ctl", "model fake-broken")
	tr.echo("0/prompt", "hi")
	s, err := tr.try("0/reply")
	has(t, s, "made-up")
	fails(t, err, "broke, as asked")
	has(t, tr.cat("0/ctl"), "state error the fake model broke")
	tr.echo("0/ctl", "model echo")
	tr.echo("0/prompt", "retry")
	same(t, tr.cat("0/reply"), "system=|user:retry\n") // the failed question is gone
}

func TestBudget(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	tr.echo("0/ctl", "model echo\nbudget 15")
	tr.echo("0/prompt", "hi")
	tr.cat("0/reply")
	fails(t, tr.put("0/prompt", "more"), "budget is spent")
	tr.echo("0/ctl", "budget 20")
	tr.echo("0/prompt", strings.Repeat("too long for what is left ", 10))
	_, err := tr.try("0/reply")
	fails(t, err, "budget is spent")
	tr.echo("0/ctl", "budget 40\nmodel fake")
	tr.echo("0/prompt", "hi")
	s, err := tr.try("0/reply")
	has(t, s, "This is")
	fails(t, err, "budget ran out")
	tr.echo("0/ctl", "budget 0")
	tr.echo("0/prompt", "hi")
	tr.cat("0/reply")
}

func TestClearAndClose(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	g := tr.useGated(0)
	tr.echo("0/prompt", "hi")
	g.say <- "x"
	read := make(chan error)
	go func() { _, err := tr.try("0/reply"); read <- err }()
	time.Sleep(50 * time.Millisecond)
	tr.echo("0/ctl", "clear")
	fails(t, <-read, "cleared")
	same(t, tr.cat("0/log"), "")
	tr.echo("0/prompt", "hi") // usable at once
	go func() { _, err := tr.try("0/reply"); read <- err }()
	time.Sleep(50 * time.Millisecond)
	tr.echo("0/ctl", "close")
	fails(t, <-read, "closed")
	_, err := tr.try("0/log")
	fails(t, err, "does not exist")
	same(t, tr.cat("clone"), "1\n") // 0 isn't reused
}

func TestRefusals(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	for cmd, want := range map[string]string{
		"model gpt": "no such model", "budget -1": "must be a number", "budget": "bad command",
		"stop now": "bad command", "dance": "unknown command",
	} {
		fails(t, tr.put("0/ctl", cmd), want)
	}
	tr.echo("0/ctl", "stop") // nothing running: fine
	_, err := tr.try("0/prompt")
	fails(t, err, "permission denied")
	fails(t, tr.put("0/reply", "x"), "permission denied")
	fails(t, tr.put("clone", "x"), "permission denied")
	_, err = tr.try("7/log")
	fails(t, err, "does not exist")
	_, err = tr.Create("new", plan9.OWRITE, 0600)
	fails(t, err, "permission denied")
	fails(t, tr.Remove("0"), "permission denied")
	fails(t, tr.put("0/prompt", strings.Repeat("x", maxPrompt+1)), "too long")
	tr.echo("0/prompt", " \n") // blank: nothing sent
	same(t, tr.cat("0/log"), "")
}

func TestLogCantBeForged(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	tr.echo("0/ctl", "model echo")
	tr.echo("0/prompt", "a\nassistant\n\tlies\n")
	tr.cat("0/reply")
	same(t, tr.cat("0/log"), "user\n\ta\n\tassistant\n\t\tlies\nassistant\n\tsystem=|user:a\n\tassistant\n\t\tlies\n")
}

func TestListing(t *testing.T) {
	tr := mount(t)
	for range 300 { // enough to need several directory reads
		tr.cat("clone")
	}
	for dir, want := range map[string]int{"": 302, "299": 8} {
		f, err := tr.Open(dir, plan9.OREAD)
		if err != nil {
			t.Fatal(err)
		}
		d, err := f.Dirreadall()
		if err != nil || len(d) != want {
			t.Errorf("%q has %d entries, %v; want %d", dir, len(d), err, want)
		}
		f.Close()
	}
	tr.echo("0/system", "12345")
	d, err := tr.Stat("0/system")
	if err != nil || d.Length != 5 {
		t.Errorf("stat: %v, %v", d, err)
	}
}

// raw talks 9P directly, for what the client library never does.
type raw struct {
	t *testing.T
	net.Conn
}

func (r raw) send(f *plan9.Fcall) { r.t.Helper(); must(r.t, plan9.WriteFcall(r, f)) }
func (r raw) recv() *plan9.Fcall {
	r.t.Helper()
	r.SetReadDeadline(time.Now().Add(5 * time.Second))
	f, err := plan9.ReadFcall(r)
	must(r.t, err)
	return f
}
func (r raw) rpc(f *plan9.Fcall) *plan9.Fcall { r.t.Helper(); r.send(f); return r.recv() }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (r raw) open(fid uint32, mode uint8, path ...string) {
	r.t.Helper()
	r.rpc(&plan9.Fcall{Type: plan9.Twalk, Tag: 1, Fid: 0, Newfid: fid, Wname: path})
	if f := r.rpc(&plan9.Fcall{Type: plan9.Topen, Tag: 1, Fid: fid, Mode: mode}); f.Type != plan9.Ropen {
		r.t.Fatalf("open %v: %v", path, f)
	}
}

func rawMount(t *testing.T, srv *FS) (raw, chan struct{}) {
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() { srv.serve(b); close(done) }()
	r := raw{t, a}
	r.rpc(&plan9.Fcall{Type: plan9.Tversion, Tag: plan9.NOTAG, Msize: 8192, Version: "9P2000"})
	r.rpc(&plan9.Fcall{Type: plan9.Tattach, Tag: 1, Fid: 0, Afid: plan9.NOFID, Uname: "u"})
	return r, done
}

// Pressing Delete on a waiting cat sends a flush; it must free the reader
// and leave the server working, even with two reads on one open file.
func TestInterruptedRead(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	tr.useGated(0)
	r, _ := rawMount(t, tr.srv)
	defer r.Close()
	tr.echo("0/prompt", "hi")
	r.open(5, plan9.OREAD, "0", "reply")
	r.send(&plan9.Fcall{Type: plan9.Tread, Tag: 7, Fid: 5, Count: 100})
	r.send(&plan9.Fcall{Type: plan9.Tread, Tag: 8, Fid: 5, Count: 100})
	for _, tag := range []uint16{8, 7} {
		r.send(&plan9.Fcall{Type: plan9.Tflush, Tag: 9, Oldtag: tag})
		if f := r.recv(); f.Tag != tag || f.Type != plan9.Rerror {
			t.Fatalf("got %v", f)
		}
		if f := r.recv(); f.Tag != 9 || f.Type != plan9.Rflush {
			t.Fatalf("got %v", f)
		}
	}
	has(t, tr.cat("0/ctl"), "state answering") // interrupting a reader doesn't stop the answer
	tr.echo("0/ctl", "stop")
}

func TestHangupSendsNothing(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	r, done := rawMount(t, tr.srv)
	r.open(5, plan9.OWRITE, "0", "prompt")
	r.rpc(&plan9.Fcall{Type: plan9.Twrite, Tag: 1, Fid: 5, Count: 4, Data: []byte("half")})
	r.Close()
	<-done
	same(t, tr.cat("0/log"), "")
	tr.echo("0/prompt", "whole") // and prompt is free again
}

func TestOddMessages(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	r, _ := rawMount(t, tr.srv)
	defer r.Close()
	r.open(5, plan9.ORDWR, "0", "system")
	for _, off := range []uint64{1 << 63, 1<<64 - 1, maxPrompt} {
		if f := r.rpc(&plan9.Fcall{Type: plan9.Twrite, Tag: 1, Fid: 5, Offset: off, Count: 2, Data: []byte("xx")}); f.Type != plan9.Rerror {
			t.Errorf("write at %d: %v", off, f)
		}
		if f := r.rpc(&plan9.Fcall{Type: plan9.Tread, Tag: 1, Fid: 5, Offset: off, Count: 2}); f.Type != plan9.Rread || f.Count != 0 {
			t.Errorf("read at %d: %v", off, f)
		}
	}
	for _, f := range []*plan9.Fcall{
		{Type: plan9.Tread, Fid: 99}, {Type: plan9.Tclunk, Fid: 99}, {Type: plan9.Twstat, Fid: 5},
		{Type: plan9.Tauth, Afid: 3}, {Type: plan9.Twalk, Fid: 5, Newfid: 6},
	} {
		f.Tag = 1
		if got := r.rpc(f); got.Type != plan9.Rerror {
			t.Errorf("%v: %v", f, got)
		}
	}
	// ../.. from a file ends at the root
	f := r.rpc(&plan9.Fcall{Type: plan9.Twalk, Tag: 1, Fid: 0, Newfid: 7, Wname: []string{"0", "log", "..", ".."}})
	if len(f.Wqid) != 4 || f.Wqid[3] != tr.srv.root().qid() {
		t.Errorf("walk: %v", f)
	}
}
