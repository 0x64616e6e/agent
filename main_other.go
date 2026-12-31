//go:build !plan9

package main

import (
	"flag"
	"fmt"
	"net"
	"os"
)

// run serves on a Unix socket. It's for trying llmfs away from Plan 9, with
// a 9P client such as plan9port's 9p.
func run(args []string) error {
	fl := flag.NewFlagSet("llmfs", flag.ExitOnError)
	sock := fl.String("s", "", "Unix socket to serve on")
	key := fl.String("k", "", "file holding the DeepSeek key")
	tkey := fl.String("t", "", "file holding the Tavily key")
	fl.Parse(args)
	if *sock == "" || fl.NArg() > 0 {
		return fmt.Errorf("usage: llmfs -s socket [-k deepseek-keyfile] [-t tavily-keyfile]")
	}
	// Each key goes to its own service only.
	files := map[string]string{"deepseek": *key, "tavily": *tkey}
	apiKey = func(service string) (string, error) {
		if files[service] == "" {
			return "", fmt.Errorf("no %s key", service)
		}
		b, err := os.ReadFile(files[service])
		if err != nil {
			return "", err
		}
		return cleanKey(string(b))
	}
	l, err := net.Listen("unix", *sock)
	if err != nil {
		return err
	}
	if err := os.Chmod(*sock, 0600); err != nil {
		return err
	}
	fs := newFS(os.Getenv("USER"))
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go fs.serve(c)
	}
}
