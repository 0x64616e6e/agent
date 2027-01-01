package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGet(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("fake")) }))
	defer plain.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file":
			w.Write([]byte("package"))
		case "/moved":
			http.Redirect(w, r, "/file", http.StatusFound)
		case "/plain":
			http.Redirect(w, r, plain.URL, http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var b bytes.Buffer
	if err := get(srv.URL+"/file", &b); err == nil {
		t.Fatal("took a file from a server whose certificate nobody vouches for")
	}
	getTransport = srv.Client().Transport
	defer func() { getTransport = http.DefaultTransport }()
	for _, p := range []string{"/file", "/moved"} {
		b.Reset()
		if err := get(srv.URL+p, &b); err != nil || b.String() != "package" {
			t.Errorf("%s: %q, %v", p, b.String(), err)
		}
	}
	for _, u := range []string{srv.URL + "/none", srv.URL + "/plain", plain.URL} {
		b.Reset()
		if err := get(u, &b); err == nil || b.Len() > 0 {
			t.Errorf("%s: %q, want an error", u, b.String())
		}
	}
}
