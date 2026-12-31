package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// Tool is something the model may ask for. The tools file describes them in
// plain lines:
//
//	tool rc Run an rc script.
//	arg command The script to run.
type Tool struct {
	Name, About string
	Args        []Arg // all are text, and all are required
}

type Arg struct{ Name, About string }

func parseTools(s string) ([]Tool, error) {
	var out []Tool
	for i, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		bad := func(why string) error { return fmt.Errorf("tools file, line %d: %s", i+1, why) }
		if len(f) < 3 || f[0] != "tool" && f[0] != "arg" {
			return nil, bad("want: tool NAME DESCRIPTION, or: arg NAME DESCRIPTION")
		}
		if !plainName(f[1]) {
			return nil, bad("names are letters, digits, _ and -")
		}
		about := strings.Join(f[2:], " ")
		if f[0] == "tool" {
			for _, t := range out {
				if t.Name == f[1] {
					return nil, bad("that tool is already there")
				}
			}
			out = append(out, Tool{Name: f[1], About: about})
			continue
		}
		if len(out) == 0 {
			return nil, bad("arg before any tool")
		}
		t := &out[len(out)-1]
		for _, a := range t.Args {
			if a.Name == f[1] {
				return nil, bad("that arg is already there")
			}
		}
		t.Args = append(t.Args, Arg{f[1], about})
	}
	return out, nil
}

func plainName(s string) bool {
	return s != "" && len(s) <= 64 && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	})
}

// ToolCall is the model asking for a tool, as it said it.
type ToolCall struct {
	ID, Name string
	RawArgs  string // JSON
}

// call is a ToolCall waiting for you: the folder call/N. Its fields are
// guarded by the conversation's lock.
type call struct {
	ToolCall
	n    int
	args []callArg

	decided, yes bool
	why          string // a refusal's reason
	writing      bool   // someone has result open
	looked       bool   // its web request was made
	finished     bool
	answer       string // what the model is told
}

type callArg struct{ name, text string }

// maxArg is the longest argument accepted.
const maxArg = 32 << 10

// check matches a request against the tools on offer. Its error goes back to
// the model, which can try again; you are never asked about a broken call.
func (t ToolCall) check(tools []Tool) ([]callArg, error) {
	for _, tool := range tools {
		if tool.Name != t.Name {
			continue
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(t.RawArgs), &got); err != nil {
			return nil, errors.New("the arguments are not valid JSON")
		}
		var args []callArg
		for _, a := range tool.Args {
			s, ok := got[a.Name].(string)
			if !ok {
				return nil, fmt.Errorf("the argument %s is missing or not a string", a.Name)
			}
			if len(s) > maxArg {
				return nil, fmt.Errorf("the argument %s is too long", a.Name)
			}
			// What you see must be what runs. A backspace, say, could
			// hide part of a command on the screen.
			if strings.ContainsFunc(s, hidden) {
				return nil, fmt.Errorf("the argument %s has control or invisible characters in it", a.Name)
			}
			if webArg[t.Name] == a.Name {
				if err := checkWeb(t.Name, s); err != nil {
					return nil, err
				}
			}
			args = append(args, callArg{a.Name, s})
			delete(got, a.Name)
		}
		for name := range got {
			return nil, fmt.Errorf("there is no argument called %.40q", name)
		}
		return args, nil
	}
	return nil, fmt.Errorf("there is no tool called %.40q", t.Name)
}

func hidden(r rune) bool { return r != '\n' && r != '\t' && !unicode.IsPrint(r) }

// clean drops control characters from the model's own words.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// clip collects a result, keeping the start and end of a long one, since
// everything kept is sent to the model and paid for.
type clip struct {
	head, tail []byte
	cut        int
}

const (
	clipHead = 17 << 10
	clipTail = 4 << 10
)

func (c *clip) add(b []byte) {
	n := min(len(b), clipHead-len(c.head))
	c.head = append(c.head, b[:n]...)
	c.tail = append(c.tail, b[n:]...)
	if over := len(c.tail) - clipTail; over > 0 {
		c.cut += over
		c.tail = append(c.tail[:0], c.tail[over:]...)
	}
}

func (c *clip) String() string {
	s := string(c.head)
	if c.cut > 0 {
		s += fmt.Sprintf("\n[%d bytes cut here]\n", c.cut)
	}
	s = strings.ToValidUTF8(s+string(c.tail), "\uFFFD")
	if strings.TrimSpace(s) == "" {
		return "(no output)"
	}
	return s
}
