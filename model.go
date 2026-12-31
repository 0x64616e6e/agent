package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Message is one side's turn in a conversation.
type Message struct {
	Role string // "user", "assistant" or "tool"
	Text string

	Calls    []ToolCall // assistant: tools it asked for
	Thoughts string     // assistant: reasoning, which some models want back
	CallID   string     // tool: the call this is the result of
}

// Request is everything a model needs to write the next answer.
type Request struct {
	System    string
	Messages  []Message
	Tools     []Tool
	MaxTokens int // most tokens to answer with; 0 means no limit
}

// Usage counts tokens.
type Usage struct{ In, Out int }

// Answer is what a model gives besides its text. If it has calls, the model
// is waiting for their results.
type Answer struct {
	Usage
	Calls    []ToolCall
	Thoughts string
}

// A Model answers a request. It calls emit with each piece of text as it
// arrives, and stops early when ctx is cancelled.
type Model interface {
	Answer(ctx context.Context, r Request, emit func(string)) (Answer, error)
}

// models lists what `cat models` shows, in order. The first is the default,
// and it's a fake one, so nothing costs money until you choose it.
var models = []struct {
	name  string
	about string
	m     Model
}{
	{"fake", "made-up answers, for trying the files", fake{delay: 30 * time.Millisecond}},
	{"fake-slow", "the same, a word a second, for trying stop", fake{delay: time.Second}},
	{"fake-broken", "fails halfway, for trying errors", fake{delay: 30 * time.Millisecond, breaks: true}},
	{"fake-tool", "asks to run one harmless command, for trying the agent", fakeTool{}},
	{"deepseek", "DeepSeek Flash; costs money", deepseek{deepseekURL, "deepseek-flash", false}},
	{"deepseek-think", "the same, thinking first; slower, costs more", deepseek{deepseekURL, "deepseek-flash", true}},
}

func findModel(name string) Model {
	for _, m := range models {
		if m.name == name {
			return m.m
		}
	}
	return nil
}

// tokens is a rough guess: about four characters each.
func tokens(s string) int { return (len(s) + 3) / 4 }

func (r Request) tokens() int {
	n := tokens(r.System)
	for _, t := range r.Tools {
		n += tokens(t.About) + 20
		for _, a := range t.Args {
			n += tokens(a.About) + 20
		}
	}
	for _, m := range r.Messages {
		n += tokens(m.Text) + tokens(m.Thoughts)
		for _, c := range m.Calls {
			n += tokens(c.RawArgs)
		}
	}
	return n
}

type fake struct {
	delay  time.Duration
	breaks bool
}

func (f fake) Answer(ctx context.Context, r Request, emit func(string)) (Answer, error) {
	last := r.Messages[len(r.Messages)-1].Text
	asked := 0
	for _, m := range r.Messages {
		if m.Role == "user" {
			asked++
		}
	}
	first, _, _ := strings.Cut(strings.TrimSpace(last), "\n")
	text := fmt.Sprintf("This is a made-up answer from the fake model.\n"+
		"You sent %d bytes, in message %d of this conversation.\n"+
		"Your first line was: %s", len(last), asked, first)

	u := Answer{Usage: Usage{In: r.tokens()}}
	words := strings.SplitAfter(text, " ")
	sent := 0
	for i, w := range words {
		if f.breaks && i == len(words)/2 {
			return u, errors.New("the fake model broke, as asked")
		}
		if r.MaxTokens > 0 && tokens(text[:sent+len(w)]) > r.MaxTokens {
			return u, errors.New("budget ran out during the answer")
		}
		select {
		case <-ctx.Done():
			return u, ctx.Err()
		case <-time.After(f.delay):
		}
		emit(w)
		sent += len(w)
		u.Out = tokens(text[:sent])
	}
	return u, nil
}

// fakeTool asks for one command, then says what came back.
type fakeTool struct{}

func (fakeTool) Answer(_ context.Context, r Request, emit func(string)) (Answer, error) {
	u := Answer{Usage: Usage{In: r.tokens(), Out: 20}}
	last := r.Messages[len(r.Messages)-1]
	switch {
	case last.Role == "tool":
		first, _, _ := strings.Cut(last.Text, "\n")
		emit("The result starts with: " + first)
	case len(r.Tools) == 0:
		emit("I have no tools here. Try me through the agent script.")
	case strings.HasPrefix(last.Text, "search ") || strings.HasPrefix(last.Text, "fetch "):
		// "search plan 9" and "fetch https://..." are for trying the web.
		tool, arg, _ := strings.Cut(strings.TrimSpace(last.Text), " ")
		b, _ := json.Marshal(map[string]string{webArg[tool]: arg})
		emit("I'd like to look that up.")
		u.Calls = []ToolCall{{ID: fmt.Sprintf("fake-%d", len(r.Messages)), Name: tool, RawArgs: string(b)}}
	default:
		emit("I'd like to look around.")
		u.Calls = []ToolCall{{
			ID:      fmt.Sprintf("fake-%d", len(r.Messages)),
			Name:    "rc",
			RawArgs: `{"command":"echo hello from the box\nls"}`,
		}}
	}
	return u, nil
}
