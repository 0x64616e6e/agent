package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	// Certificate authorities, for systems that don't have a list.
	_ "golang.org/x/crypto/x509roots/fallback"
)

// deepseek talks to api.deepseek.com, whose answers arrive as a stream of
// "data: {json}" lines ending in "data: [DONE]".
type deepseek struct {
	url   string
	model string
	think bool // reason first; slower, and the reasoning is billed too
}

const deepseekURL = "https://api.deepseek.com/chat/completions"

// apiKey finds the key for a service. Each system has its own way: factotum
// on Plan 9, a file elsewhere. It's asked every time, so llmfs keeps no copy.
var apiKey = func(service string) (string, error) {
	return "", errors.New("no key for " + service)
}

// quietLimit is how long to wait for the next piece of an answer.
var quietLimit = 2 * time.Minute

// Redirects are refused: the key goes to the address above and nowhere else.
var web = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type dsMessage struct {
	Role     string   `json:"role"`
	Content  string   `json:"content"`
	Thoughts string   `json:"reasoning_content,omitempty"`
	Calls    []dsCall `json:"tool_calls,omitempty"`
	CallID   string   `json:"tool_call_id,omitempty"`
}

type dsCall struct {
	Index int    `json:"index"`
	ID    string `json:"id,omitempty"`
	Type  string `json:"type,omitempty"`
	Func  struct {
		Name string `json:"name,omitempty"`
		Args string `json:"arguments"`
	} `json:"function"`
}

type dsChunk struct {
	Choices []struct {
		Delta struct {
			Content  string   `json:"content"`
			Thoughts string   `json:"reasoning_content"`
			Calls    []dsCall `json:"tool_calls"`
		} `json:"delta"`
		Finish string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		In  int `json:"prompt_tokens"`
		Out int `json:"completion_tokens"`
	} `json:"usage"`
	Error *dsError `json:"error"`
}

type dsError struct {
	Message string `json:"message"`
}

func (d deepseek) Answer(ctx context.Context, r Request, emit func(string)) (Answer, error) {
	key, err := apiKey("deepseek")
	if err != nil {
		return Answer{}, err
	}

	var msgs []dsMessage
	if r.System != "" {
		msgs = append(msgs, dsMessage{Role: "system", Content: r.System})
	}
	for _, m := range r.Messages {
		d := dsMessage{Role: m.Role, Content: m.Text, CallID: m.CallID}
		for i, c := range m.Calls {
			dc := dsCall{Index: i, ID: c.ID, Type: "function"}
			dc.Func.Name, dc.Func.Args = c.Name, c.RawArgs
			d.Calls = append(d.Calls, dc)
			d.Thoughts = m.Thoughts // wanted back only with calls
		}
		msgs = append(msgs, d)
	}
	thinking := "disabled"
	if d.think {
		thinking = "enabled"
	}
	ask := map[string]any{
		"model":          d.model,
		"messages":       msgs,
		"stream":         true,
		"stream_options": map[string]bool{"include_usage": true},
		"thinking":       map[string]string{"type": thinking},
	}
	if len(r.Tools) > 0 {
		ask["tools"] = dsTools(r.Tools)
	}
	if r.MaxTokens > 0 {
		ask["max_tokens"] = min(r.MaxTokens, 384<<10)
	}
	body, err := json.Marshal(ask)
	if err != nil {
		return Answer{}, err
	}

	// Give up if the line goes quiet.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	quiet := time.AfterFunc(quietLimit, func() {
		cancel(fmt.Errorf("nothing from deepseek for %v", quietLimit))
	})
	defer quiet.Stop()

	req, err := http.NewRequestWithContext(ctx, "POST", d.url, bytes.NewReader(body))
	if err != nil {
		return Answer{}, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := web.Do(req)
	if err != nil {
		return Answer{}, because(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Answer{}, refusal(resp)
	}

	// The real count comes last. Until then, guess, so that a stopped
	// answer still counts towards the budget.
	u := Answer{Usage: Usage{In: r.tokens()}}
	var calls []dsCall
	finish := ""
	got := 0
	lines := bufio.NewReader(resp.Body)
	for {
		line, err := lines.ReadString('\n')
		quiet.Reset(quietLimit)
		data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
		if data = strings.TrimSpace(data); ok && data == "[DONE]" {
			break
		} else if ok {
			var c dsChunk
			if err := json.Unmarshal([]byte(data), &c); err != nil {
				return u, fmt.Errorf("can't read deepseek's answer: %v", err)
			}
			if c.Error != nil {
				return u, fmt.Errorf("deepseek: %s", c.Error.Message)
			}
			for _, ch := range c.Choices {
				if ch.Delta.Content != "" {
					emit(ch.Delta.Content)
					got += len(ch.Delta.Content)
				}
				u.Thoughts += ch.Delta.Thoughts
				got += len(ch.Delta.Thoughts)
				for _, c := range ch.Delta.Calls {
					if c.Index < 0 || c.Index > len(calls) || c.Index > 63 {
						return u, errors.New("deepseek's tool calls are out of order")
					}
					if c.Index == len(calls) {
						calls = append(calls, dsCall{})
					}
					k := &calls[c.Index]
					k.ID += c.ID
					k.Func.Name += c.Func.Name
					k.Func.Args += c.Func.Args
					got += len(c.Func.Args)
				}
				u.Out = (got + 3) / 4
				if ch.Finish != "" {
					finish = ch.Finish
				}
			}
			if c.Usage != nil {
				u.Usage = Usage{In: c.Usage.In, Out: c.Usage.Out}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return u, because(ctx, err)
		}
	}
	switch finish {
	case "stop", "tool_calls":
		for _, c := range calls {
			u.Calls = append(u.Calls, ToolCall{c.ID, c.Func.Name, c.Func.Args})
		}
		return u, nil
	case "length":
		if r.MaxTokens > 0 {
			return u, errors.New("budget ran out during the answer")
		}
		return u, errors.New("the answer reached the model's length limit")
	case "":
		return u, errors.New("deepseek hung up during the answer")
	}
	return u, fmt.Errorf("deepseek ended the answer early: %s", finish)
}

// dsTools describes the tools in JSON Schema, as the API wants.
func dsTools(tools []Tool) []any {
	var out []any
	for _, t := range tools {
		props := map[string]any{}
		names := []string{}
		for _, a := range t.Args {
			props[a.Name] = map[string]string{"type": "string", "description": a.About}
			names = append(names, a.Name)
		}
		out = append(out, map[string]any{"type": "function", "function": map[string]any{
			"name": t.Name, "description": t.About,
			"parameters": map[string]any{"type": "object", "properties": props, "required": names},
		}})
	}
	return out
}

// because prefers the reason we cancelled over "context canceled".
func because(ctx context.Context, err error) error {
	if c := context.Cause(ctx); c != nil {
		return c
	}
	return err
}

func refusal(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var e struct {
		Error dsError `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
		return fmt.Errorf("deepseek: %s", e.Error.Message)
	}
	return fmt.Errorf("deepseek: %s", resp.Status)
}

// cleanKey rejects anything that isn't one plain word, without showing it.
func cleanKey(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", errors.New("the stored key is empty or has odd characters in it")
	}
	return s, nil
}
