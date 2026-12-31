//go:build !plan9

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"9fans.net/go/plan9"
)

const rcTool = "tool rc Run an rc script.\narg command The script.\n"

// scripted plays its steps in order and remembers what it was sent.
type scripted struct {
	steps []Answer
	text  string
	seen  *[]Request
}

func (s scripted) Answer(_ context.Context, r Request, emit func(string)) (Answer, error) {
	*s.seen = append(*s.seen, r)
	emit(fmt.Sprintf("%s%d", s.text, len(*s.seen)))
	if n := len(*s.seen); n <= len(s.steps) {
		return s.steps[n-1], nil
	}
	return Answer{}, nil
}

func rc(id, cmd string) ToolCall {
	b, _ := json.Marshal(map[string]string{"command": cmd})
	return ToolCall{id, "rc", string(b)}
}

func (tr tree) script(steps ...Answer) *[]Request {
	tr.t.Helper()
	tr.cat("clone")
	tr.echo("0/tools", rcTool)
	seen := new([]Request)
	c := tr.srv.convs[0]
	i := len(models) - 1
	models = append(models[:i+1:i+1], models[i])
	models[i+1].name, models[i+1].m = "scripted", scripted{steps, "step", seen}
	c.mu.Lock()
	c.model = "scripted"
	c.mu.Unlock()
	return seen
}

func (tr tree) ls(dir string) string {
	tr.t.Helper()
	f, err := tr.Open(dir, plan9.OREAD)
	if err != nil {
		tr.t.Fatalf("ls %s: %v", dir, err)
	}
	defer f.Close()
	ds, err := f.Dirreadall()
	if err != nil {
		tr.t.Fatal(err)
	}
	var out []string
	for _, d := range ds {
		out = append(out, d.Name)
	}
	return strings.Join(out, " ")
}

func TestToolLoop(t *testing.T) {
	tr := mount(t)
	seen := tr.script(Answer{Calls: []ToolCall{rc("a", "ls\ndate"), rc("b", "pwd")}, Thoughts: "hmm"})
	tr.echo("0/prompt", "go")
	same(t, tr.cat("0/reply"), "step1\n") // pauses for the calls
	has(t, tr.cat("0/ctl"), "state waiting for call 0 1")
	same(t, tr.ls("0/call"), "0 1")
	same(t, tr.ls("0/call/0"), "name arg approve result web")
	same(t, tr.cat("0/call/0/name"), "rc\n")
	same(t, tr.ls("0/call/0/arg"), "command")
	same(t, tr.cat("0/call/0/arg/command"), "ls\ndate") // exactly, no newline added
	fails(t, tr.put("0/prompt", "hello?"), "busy")

	tr.echo("0/call/1/approve", "yes\n")
	same(t, tr.cat("0/call/1/approve"), "yes\n")
	tr.echo("0/call/1/result", "/usr/glenda\n")
	same(t, tr.ls("0/call"), "0") // answered out of order, still waiting
	tr.echo("0/call/0/approve", "yes")
	tr.echo("0/call/0/result", "")
	same(t, tr.cat("0/reply"), "step2\n") // only what's new
	same(t, tr.ls("0/call"), "")
	has(t, tr.cat("0/ctl"), "state idle")

	m := (*seen)[1].Messages
	if len(m) != 4 || m[1].Thoughts != "hmm" || len(m[1].Calls) != 2 ||
		m[2].CallID != "a" || m[2].Text != "(no output)" || m[3].CallID != "b" || m[3].Text != "/usr/glenda\n" {
		t.Errorf("second request: %+v", m)
	}
	tr.echo("0/prompt", "again")
	tr.cat("0/reply")
	if n := len((*seen)[2].Messages); n != 6 {
		t.Errorf("history has %d messages, want 6", n)
	}
	same(t, tr.cat("0/log"), "user\n\tgo\nassistant\n\tstep1\ncall 0 rc\n\tcommand:\n\tls\n\tdate\ncall 1 rc\n\tcommand:\n\tpwd\n"+
		"approved 1\nresult 1\n\t/usr/glenda\napproved 0\nresult 0\n\t(no output)\nassistant\n\tstep2\nuser\n\tagain\nassistant\n\tstep3\n")
}

func TestNothingRunsUnapproved(t *testing.T) {
	tr := mount(t)
	seen := tr.script(Answer{Calls: []ToolCall{rc("a", "rm x")}})
	tr.echo("0/prompt", "go")
	tr.cat("0/reply")
	fails(t, tr.put("0/call/0/result", "sneaky"), "not approved yet")
	for _, s := range []string{"", "maybe", "y", "YES", "yes please", "yesno", "\n"} {
		fails(t, tr.put("0/call/0/approve", s), "write yes, or no")
	}
	fails(t, tr.put("0/call/0/arg/command", "ls"), "permission denied")
	tr.echo("0/call/0/approve", "no use mv to /tmp instead\n")
	same(t, tr.cat("0/reply"), "step2\n")
	has(t, (*seen)[1].Messages[2].Text, "did not run. They said: use mv to /tmp instead")
	_, err := tr.try("0/call/0/name")
	fails(t, err, "not found")
	has(t, tr.cat("0/log"), "refused 0\n\tuse mv")
}

// Someone may hold a call's files open after it's over.
func TestLateToACall(t *testing.T) {
	tr := mount(t)
	tr.script(Answer{Calls: []ToolCall{rc("a", "ls")}})
	tr.echo("0/prompt", "go")
	tr.cat("0/reply")
	ap, err := tr.Open("0/call/0/approve", plan9.OWRITE)
	must(t, err)
	tr.echo("0/call/0/approve", "yes")
	_, err = ap.Write([]byte("no"))
	fails(t, err, "already decided")
	r1, err := tr.Open("0/call/0/result", plan9.OWRITE)
	must(t, err)
	fails(t, tr.put("0/call/0/result", "x"), "already open")
	r1.Write([]byte("late"))
	tr.echo("0/ctl", "stop")
	for tr.ls("0/call") != "" {
		time.Sleep(time.Millisecond)
	}
	r1.Close() // too late to matter
	_, err = ap.Write([]byte("yes"))
	fails(t, err, "that call is over")
	has(t, tr.cat("0/ctl"), "state idle")
	if strings.Contains(tr.cat("0/log"), "late") {
		t.Error("a late result was used")
	}
}

func TestApproveWaits(t *testing.T) {
	tr := mount(t)
	tr.script(Answer{Calls: []ToolCall{rc("a", "ls"), rc("b", "ls")}})
	tr.echo("0/prompt", "go")
	tr.cat("0/reply")
	type res struct {
		s   string
		err error
	}
	wait := func(n string) chan res {
		c := make(chan res, 1)
		go func() { s, err := tr.try("0/call/" + n + "/approve"); c <- res{s, err} }()
		select {
		case r := <-c:
			t.Fatalf("didn't wait: %+v", r)
		case <-time.After(50 * time.Millisecond):
		}
		return c
	}
	a, b := wait("0"), wait("1")
	tr.echo("0/call/0/approve", "no")
	if r := <-a; r.s != "no\n" || r.err != nil {
		t.Errorf("got %+v", r)
	}
	tr.echo("0/ctl", "stop")
	fails(t, (<-b).err, "that call is over")
}

// Stopping partway must leave a history in which every call has a result.
func TestStopDuringCalls(t *testing.T) {
	tr := mount(t)
	seen := tr.script(Answer{Calls: []ToolCall{rc("a", "ls"), rc("b", "rm x")}})
	tr.echo("0/prompt", "go")
	tr.cat("0/reply")
	tr.echo("0/call/0/approve", "yes")
	tr.echo("0/call/0/result", "out")
	tr.echo("0/ctl", "stop")
	for strings.Contains(tr.cat("0/ctl"), "waiting") {
		time.Sleep(time.Millisecond)
	}
	tr.echo("0/prompt", "next")
	tr.cat("0/reply")
	m := (*seen)[1].Messages
	if len(m) != 5 || m[2].Text != "out" || !strings.Contains(m[3].Text, "stopped this before it ran") || m[4].Text != "next" {
		t.Errorf("got %+v", m)
	}
}

func TestBrokenCallsNeverReachYou(t *testing.T) {
	bad := map[string]ToolCall{
		"no tool called":              {"1", "bash", `{"command":"ls"}`},
		"not valid JSON":              {"2", "rc", `{"command":`},
		"missing or not a string":     {"3", "rc", `{"command":7}`},
		"no argument called":          {"4", "rc", `{"command":"ls","sudo":"yes"}`},
		"control or invisible":        rc("5", "rm -rf /\b\b\b\b\b\b\b\bls"),
		"command has control or invi": rc("6", "ls \u202e gnp"),
		"is too long":                 rc("7", strings.Repeat("x", maxArg+1)),
	}
	for want, call := range bad {
		t.Run(want, func(t *testing.T) {
			tr := mount(t)
			seen := tr.script(Answer{Calls: []ToolCall{call}})
			tr.echo("0/prompt", "go")
			same(t, tr.cat("0/reply"), "step1\nstep2\n") // straight on, no pause
			has(t, (*seen)[1].Messages[2].Text, want)
		})
	}
}

func TestEndlessBrokenCalls(t *testing.T) {
	tr := mount(t)
	steps := make([]Answer, maxSteps+5)
	for i := range steps {
		steps[i].Calls = []ToolCall{{"x", "nope", "{}"}}
	}
	tr.script(steps...)
	tr.echo("0/prompt", "go")
	_, err := tr.try("0/reply")
	fails(t, err, "too many times")
}

func TestLongResultIsCut(t *testing.T) {
	tr := mount(t)
	seen := tr.script(Answer{Calls: []ToolCall{rc("a", "cat big")}})
	tr.echo("0/prompt", "go")
	tr.cat("0/reply")
	tr.echo("0/call/0/approve", "yes")
	tr.echo("0/call/0/result", "START"+strings.Repeat("é", 100000)+"END")
	tr.cat("0/reply")
	s := (*seen)[1].Messages[2].Text
	if len(s) > clipHead+clipTail+100 || !strings.HasPrefix(s, "START") || !strings.HasSuffix(s, "END") {
		t.Errorf("%d bytes, %q...%q", len(s), s[:10], s[len(s)-10:])
	}
	has(t, s, "bytes cut here")
}

func TestToolsFile(t *testing.T) {
	tr := mount(t)
	tr.cat("clone")
	for in, want := range map[string]string{
		"tool rc":                    "line 1: want",
		"arg x y z":                  "arg before any tool",
		"tool a/b c":                 "names are",
		"tool a b\ntool a c":         "line 2: that tool",
		"tool a b\narg x y\narg x z": "line 3: that arg",
		"hello there you":            "line 1: want",
	} {
		tr.echo("0/tools", in)
		fails(t, tr.put("0/prompt", "hi"), want)
	}
	tr.echo("0/tools", rcTool)
	same(t, tr.cat("0/tools"), rcTool)
	tr.echo("0/prompt", "hi")
	tr.cat("0/reply")
}

func TestModelTextIsCleaned(t *testing.T) {
	same(t, clean("a\b\x1b[2Kb\n\tc\r\u0085é"), "a[2Kb\n\tcé")
}

func TestDeepSeekTools(t *testing.T) {
	var asks []string
	tr := pretend(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		asks = append(asks, string(b))
		if len(asks) > 1 {
			say(w, "done")
			finish(w, "stop")
			return
		}
		for _, d := range []string{
			`{"reasoning_content":"let me "}`, `{"reasoning_content":"look"}`,
			`{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"rc","arguments":""}}]}`,
			`{"tool_calls":[{"index":0,"function":{"arguments":"{\"command\":"}}]}`,
			`{"tool_calls":[{"index":0,"function":{"arguments":"\"ls\"}"}}]}`,
			`{"tool_calls":[{"index":1,"id":"c2","type":"function","function":{"name":"rc","arguments":"{\"command\":\"pwd\"}"}}]}`,
		} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":%s}]}\n\n", d)
		}
		finish(w, "tool_calls")
	})
	tr.echo("0/tools", rcTool)
	tr.echo("0/prompt", "go")
	same(t, tr.cat("0/reply"), "")
	same(t, tr.cat("0/call/0/arg/command"), "ls")
	same(t, tr.cat("0/call/1/arg/command"), "pwd")
	for _, n := range []string{"0", "1"} {
		tr.echo("0/call/"+n+"/approve", "yes")
		tr.echo("0/call/"+n+"/result", "out"+n)
	}
	same(t, tr.cat("0/reply"), "done\n")
	has(t, asks[0], `"tools":[{"function":{"description":"Run an rc script.","name":"rc","parameters":{"properties":{"command":{"description":"The script.","type":"string"}},"required":["command"],"type":"object"}},"type":"function"}]`)
	has(t, asks[1], `{"role":"assistant","content":"","reasoning_content":"let me look","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"rc","arguments":"{\"command\":\"ls\"}"}},`)
	has(t, asks[1], `{"role":"tool","content":"out1","tool_call_id":"c2"}`)
}

// See TestRealDeepSeek.
func TestRealDeepSeekTools(t *testing.T) {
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
		tr.echo(n+"/ctl", "model "+m+"\nbudget 8000")
		tr.echo(n+"/tools", rcTool)
		tr.echo(n+"/prompt", "Use the rc tool to find out what is in the file secret.txt, then tell me the word in it.")
		tr.cat(n + "/reply")
		for range 5 {
			ids := strings.Fields(tr.ls(n + "/call"))
			if len(ids) == 0 {
				break
			}
			for _, k := range ids {
				tr.echo(n+"/call/"+k+"/approve", "yes")
				tr.echo(n+"/call/"+k+"/result", "the word is pelican\n")
			}
			tr.cat(n + "/reply")
		}
		tr.echo(n+"/prompt", "Spell that word backwards. No tools.")
		has(t, strings.ToLower(tr.cat(n+"/reply")), "nacilep")
		t.Logf("%s\n%s%s", m, tr.cat(n+"/log"), tr.cat(n+"/usage"))
	}
}
