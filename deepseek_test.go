//go:build !plan9

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const testKey = "sk-very-secret"

// pretend mounts llmfs with its deepseek models pointed at h.
func pretend(t *testing.T, h http.HandlerFunc) tree {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	oldKey, oldModels := apiKey, models
	t.Cleanup(func() { apiKey, models = oldKey, oldModels })
	apiKey = func(string) (string, error) { return testKey, nil }
	models = slices.Clone(models)
	for i := range models {
		if d, ok := models[i].m.(deepseek); ok {
			d.url = s.URL
			models[i].m = d
		}
	}
	tr := mount(t)
	tr.cat("clone")
	tr.echo("0/ctl", "model deepseek")
	return tr
}

func say(w io.Writer, text string) {
	b, _ := json.Marshal(text)
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}],\"usage\":null}\n\n", b)
	w.(http.Flusher).Flush()
}

func finish(w io.Writer, why string) {
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"\"},\"finish_reason\":%q}],\"usage\":{\"prompt_tokens\":36,\"completion_tokens\":7}}\n\ndata: [DONE]\n\n", why)
}

func TestDeepSeek(t *testing.T) {
	var asks []map[string]any
	tr := pretend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			t.Errorf("bad authorization")
		}
		var a map[string]any
		json.NewDecoder(r.Body).Decode(&a)
		asks = append(asks, a)
		fmt.Fprint(w, ": keep-alive\n\ndata: {\"choices\":[{\"delta\":{\"content\":null,\"reasoning_content\":\"hmm\"}}]}\n\n")
		say(w, "Hi \"you\"\n")
		say(w, "é✓")
		finish(w, "stop")
	})
	tr.echo("0/system", "be nice")
	tr.echo("0/prompt", "hello")
	same(t, tr.cat("0/reply"), "Hi \"you\"\né✓\n")
	same(t, tr.cat("0/usage"), "in 36\nout 7\ntotal 43\n")
	tr.echo("0/ctl", "model deepseek-think")
	tr.echo("0/prompt", "more")
	tr.cat("0/reply")

	a, _ := json.Marshal(asks[0]["messages"])
	same(t, string(a), `[{"content":"be nice","role":"system"},{"content":"hello","role":"user"}]`)
	if n := len(asks[1]["messages"].([]any)); n != 4 {
		t.Errorf("second request had %d messages, want 4", n)
	}
	for i, want := range []string{"disabled", "enabled"} {
		same(t, asks[i]["thinking"].(map[string]any)["type"].(string), want)
	}
	if m := asks[0]["max_tokens"].(float64); m < startBudget-100 || m >= startBudget {
		t.Errorf("max_tokens %v, want just under the budget", m)
	}
	for _, f := range []string{"0/ctl", "0/log", "0/usage", "0/system", "models"} {
		if strings.Contains(tr.cat(f), testKey) {
			t.Errorf("%s shows the key", f)
		}
	}
}

func TestDeepSeekTroubles(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed a redirect")
	}))
	defer elsewhere.Close()
	for name, c := range map[string]struct {
		h    http.HandlerFunc
		text string
		err  string
	}{
		"bad key": {func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"message":"Authentication Fails"}}`)
		}, "", "deepseek: Authentication Fails"},
		"not json": {func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "<html>oops", 503)
		}, "", "503"},
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.URL, 307)
		}, "", "307"},
		"length": {func(w http.ResponseWriter, r *http.Request) {
			say(w, "part")
			finish(w, "length")
		}, "part\n", "budget ran out"},
		"filtered": {func(w http.ResponseWriter, r *http.Request) {
			finish(w, "content_filter")
		}, "", "ended the answer early: content_filter"},
		"hangup": {func(w http.ResponseWriter, r *http.Request) {
			say(w, "part")
			panic(http.ErrAbortHandler)
		}, "part\n", "EOF"},
		"ends without finishing": {func(w http.ResponseWriter, r *http.Request) {
			say(w, "part")
		}, "part\n", "hung up"},
		"error in the stream": {func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "data: {\"error\":{\"message\":\"overloaded\"}}\n\n")
		}, "", "deepseek: overloaded"},
		"garbage": {func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "data: {nope\n\n")
		}, "", "can't read"},
	} {
		t.Run(name, func(t *testing.T) {
			tr := pretend(t, c.h)
			tr.echo("0/prompt", "hi")
			s, err := tr.try("0/reply")
			same(t, s, c.text)
			fails(t, err, c.err)
			if strings.Contains(err.Error(), testKey) {
				t.Error("the error shows the key")
			}
		})
	}
}

func TestDeepSeekStopAndQuiet(t *testing.T) {
	gone := make(chan bool, 2)
	tr := pretend(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		say(w, "some words")
		<-r.Context().Done()
		gone <- true
	})
	tr.echo("0/prompt", "hi")
	for !strings.Contains(tr.cat("0/log"), "words") {
		time.Sleep(5 * time.Millisecond)
	}
	tr.echo("0/ctl", "stop")
	same(t, tr.cat("0/reply"), "some words\n")
	<-gone // the connection was dropped, so DeepSeek stops too
	same(t, tr.cat("0/usage"), "in 1\nout 3\ntotal 4\n")

	old := quietLimit
	quietLimit = 100 * time.Millisecond
	defer func() { quietLimit = old }()
	tr.echo("0/prompt", "hi")
	_, err := tr.try("0/reply")
	fails(t, err, "nothing from deepseek for")
	<-gone
}

func TestNoKey(t *testing.T) {
	tr := pretend(t, func(http.ResponseWriter, *http.Request) { t.Error("asked anyway") })
	apiKey = func(string) (string, error) { return "", errors.New("no deepseek key") }
	tr.echo("0/prompt", "hi")
	_, err := tr.try("0/reply")
	fails(t, err, "no deepseek key")
	for _, k := range []string{"", " \n", "two words", "new\nline", "caf\u00e9"} {
		if _, err := cleanKey(k); err == nil {
			t.Errorf("cleanKey accepted %q", k)
		}
	}
	if k, err := cleanKey(testKey + "\r\n"); k != testKey || err != nil {
		t.Errorf("cleanKey: %q, %v", k, err)
	}
}

func TestUnquote(t *testing.T) {
	for in, want := range map[string][]string{
		"api sk-123":        {"api", "sk-123"},
		"'a b' 'it''s' ''":  {"a b", "it's", ""},
		"  x\ty\n":          {"x", "y"},
		"":                  nil,
		"glenda 'p@ss=w d'": {"glenda", "p@ss=w d"},
	} {
		if got := unquote(in); !slices.Equal(got, want) {
			t.Errorf("unquote(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestRealDeepSeek costs a fraction of a cent. Run it with
//
//	DEEPSEEK_KEY_FILE=~/.deepseek_api_key go test -run Real -v .
func TestRealDeepSeek(t *testing.T) {
	file := os.Getenv("DEEPSEEK_KEY_FILE")
	if file == "" {
		t.Skip("DEEPSEEK_KEY_FILE isn't set")
	}
	old := apiKey
	defer func() { apiKey = old }()
	apiKey = func(string) (string, error) {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		return cleanKey(string(b))
	}
	tr := mount(t)
	for _, m := range []string{"deepseek", "deepseek-think"} {
		n := strings.TrimSpace(tr.cat("clone"))
		tr.echo(n+"/ctl", "model "+m+"\nbudget 3000")
		tr.echo(n+"/system", "Answer in one short line.")
		tr.echo(n+"/prompt", "Remember the word heron. Say ok.")
		tr.cat(n + "/reply")
		tr.echo(n+"/prompt", "Which word did I ask you to remember?")
		has(t, strings.ToLower(tr.cat(n+"/reply")), "heron")
		t.Logf("%s\n%s%s", m, tr.cat(n+"/log"), tr.cat(n+"/usage"))
	}
}
