package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// Factotum is Plan 9's key keeper: a file server that holds secrets, so that
// programs don't have to. A conversation with it is writes and reads on
// /mnt/factotum/rpc.

func init() { apiKey = factotumKey }

func factotumKey(service string) (string, error) {
	f, err := os.OpenFile("/mnt/factotum/rpc", os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := rpc(f, "start proto=pass role=client service="+service); err != nil {
		if errors.Is(err, errNeedKey) {
			return "", fmt.Errorf("no %s key; add it with: auth/factotum -g 'proto=pass service=%s user=api !password?'", service, service)
		}
		return "", err
	}
	s, err := rpc(f, "read") // user and password, quoted as rc would
	if err != nil {
		return "", err
	}
	w := unquote(s)
	if len(w) != 2 {
		return "", errors.New("factotum gave an answer I don't understand")
	}
	return cleanKey(w[1])
}

var errNeedKey = errors.New("factotum has no such key")

func rpc(f *os.File, msg string) (string, error) {
	if _, err := f.Write([]byte(msg)); err != nil {
		return "", err
	}
	b := make([]byte, 8192)
	n, err := f.Read(b)
	if err != nil {
		return "", err
	}
	verb, rest, _ := strings.Cut(string(b[:n]), " ")
	switch verb {
	case "ok":
		return rest, nil
	case "needkey", "badkey":
		return "", errNeedKey
	}
	if strings.Contains(rest, "no key") {
		return "", errNeedKey
	}
	return "", fmt.Errorf("factotum: %s", verb) // not the rest: it might hold a secret
}
