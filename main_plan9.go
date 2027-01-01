package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// run starts the server in the background and returns once the files are
// there, as Plan 9's own file servers do. Go can't fork, so it starts itself
// again with -f and waits to hear that it's ready.
func run(args []string) error {
	fl := flag.NewFlagSet("llmfs", flag.ExitOnError)
	mtpt := fl.String("m", "/mnt/llm", "where to mount")
	name := fl.String("s", "llm", "name in /srv")
	fg := fl.Bool("f", false, "stay in the foreground")
	from := fl.String("get", "", "write what's at this https address to standard output, and stop")
	fl.Parse(args)
	if fl.NArg() > 0 {
		return fmt.Errorf("unexpected argument: %s", fl.Arg(0))
	}
	if *from != "" {
		return get(*from, os.Stdout)
	}
	if *fg {
		return serve(*name, *mtpt)
	}

	cmd := exec.Command(self(), append([]string{"-f"}, args...)...)
	cmd.Stderr = os.Stderr
	// Its own note group, so Delete in this window doesn't reach it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Rfork: syscall.RFNOTEG}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	b := make([]byte, 16)
	if n, _ := out.Read(b); !strings.HasPrefix(string(b[:n]), "ready") {
		os.Exit(1) // it has already said why
	}
	return nil
}

func self() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return os.Args[0]
}

func serve(name, mtpt string) error {
	ours, theirs, err := os.Pipe() // Plan 9 pipes go both ways
	if err != nil {
		return err
	}
	// Posting a file descriptor in /srv lets any of the user's windows
	// mount it. ORCLOSE removes the entry when this process ends.
	const orclose = 0x40
	post := "/srv/" + name
	fd, err := syscall.Create(post, syscall.O_WRONLY|orclose, 0600)
	if err != nil {
		return fmt.Errorf("can't post %s (is llmfs already running?): %v", post, err)
	}
	if _, err := syscall.Write(fd, fmt.Appendf(nil, "%d", theirs.Fd())); err != nil {
		return err
	}
	theirs.Close()

	user := os.Getenv("user")
	if user == "" {
		user = "none"
	}
	ended := make(chan error, 1)
	go func() { ended <- newFS(user).serve(duplex{ours}) }()

	// The namespace is shared with the shell that started us, so mounting
	// here makes the files appear there.
	sfd, err := syscall.Open(post, syscall.O_RDWR)
	if err != nil {
		return err
	}
	const mrepl = 0
	if err := syscall.Mount(sfd, -1, mtpt, mrepl, ""); err != nil {
		return fmt.Errorf("can't mount on %s: %v", mtpt, err)
	}
	fmt.Println("ready")
	os.Stdout.Close()
	err = <-ended
	syscall.Close(fd)
	return err
}

// duplex turns a Plan 9 hangup into a plain end of file.
type duplex struct{ *os.File }

func (d duplex) Read(b []byte) (int, error) {
	n, err := d.File.Read(b)
	if err != nil && !errors.Is(err, io.EOF) && strings.Contains(err.Error(), "hungup") {
		err = io.EOF
	}
	return n, err
}
