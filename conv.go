package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
)

var (
	errClosed = errors.New("conversation is closed")
	errBusy   = errors.New("conversation is busy: wait for the answer, or write stop to ctl")
	errInUse  = errors.New("prompt is already open")
	errBudget = errors.New("budget is spent")

	errCallOver = errors.New("that call is over")
)

// startBudget is what a new conversation may use before you raise it.
const startBudget = 100_000

// maxSteps is how often one prompt may lead to tool calls.
const maxSteps = 200

// maxPrompt is the largest message accepted.
const maxPrompt = 4 << 20

// Conv is one conversation: the folder /mnt/llm/N.
type Conv struct {
	id int

	mu      sync.Mutex
	changed *sync.Cond // something below changed; blocked readers look again

	model     string
	budget    int // most tokens to use in all; 0 means no limit
	system    []byte
	tools     []byte
	history   []Message
	log       []byte
	used      Usage
	turn      *turn   // the latest answer, or part of one; nil before the first
	now       *job    // the answer being made; nil when idle
	calls     []*call // tools the model is waiting for
	nextCall  int
	prompting bool // someone has prompt open
	writing   int  // how many result files are open
	closed    bool
}

// job identifies one run, and stops it.
type job struct{ stop context.CancelFunc }

// turn is one answer, growing until done. When the model stops to ask for
// tools, that ends one turn, and what it says afterwards is the next.
type turn struct {
	text []byte
	done bool
	err  error
}

func (t *turn) end(err error) {
	if !t.done {
		t.newline() // so cat leaves the shell's prompt on its own line
		t.done, t.err = true, err
	}
}

func (t *turn) newline() {
	if len(t.text) > 0 && !bytes.HasSuffix(t.text, []byte("\n")) {
		t.text = append(t.text, '\n')
	}
}

func newConv(id int) *Conv {
	c := &Conv{id: id, model: models[0].name, budget: startBudget}
	c.changed = sync.NewCond(&c.mu)
	return c
}

func (c *Conv) busy() bool { return c.now != nil }

func (c *Conv) spent() bool {
	return c.budget > 0 && c.used.In+c.used.Out >= c.budget
}

// openPrompt claims the prompt file. Refusing here, not at close, is what
// lets the shell show the error.
func (c *Conv) openPrompt() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.closed:
		return errClosed
	case c.busy():
		return errBusy
	case c.prompting:
		return errInUse
	case c.spent():
		return errBudget
	}
	if _, err := parseTools(string(c.tools)); err != nil {
		return err
	}
	c.prompting = true
	return nil
}

// closePrompt sends the message, if there is one. It returns at once; the
// answer grows in the background.
func (c *Conv) closePrompt(msg []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prompting = false
	defer c.changed.Broadcast()
	if c.closed || len(bytes.TrimSpace(msg)) == 0 {
		return
	}
	c.turn = &turn{}
	c.logf("user", string(msg))

	tools, err := parseTools(string(c.tools))
	if err != nil { // changed since the prompt was opened
		c.finish(err)
		return
	}
	r := Request{
		System:   string(c.system),
		Tools:    tools,
		Messages: append(slices.Clone(c.history), Message{Role: "user", Text: string(msg)}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.now = &job{cancel}
	go c.run(ctx, c.now, findModel(c.model), r)
}

// run is the back and forth that answers one prompt: ask the model, and if
// it wants tools, wait for their results and ask again.
func (c *Conv) run(ctx context.Context, me *job, m Model, r Request) {
	defer me.stop()
	defer c.wakeOn(ctx)()
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.changed.Broadcast()

	for step := 0; ; step++ {
		if c.now != me {
			return // cleared or closed: this belongs to nothing
		}
		// Once tools have run, what happened is remembered even if a
		// later step fails. A question that failed at once isn't, so it
		// can be asked again.
		if step > 0 {
			c.history = r.Messages
		}
		if step == maxSteps {
			c.finish(errors.New("the model asked for tools too many times"))
			return
		}
		r.MaxTokens = 0
		if c.budget > 0 {
			r.MaxTokens = c.budget - c.used.In - c.used.Out - r.tokens()
			if r.MaxTokens <= 0 {
				c.finish(errBudget)
				return
			}
		}

		c.logStart("assistant")
		t := c.turn
		start := len(t.text)
		c.mu.Unlock()
		a, err := m.Answer(ctx, r, func(s string) {
			s = clean(s)
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.now == me {
				t.text = append(t.text, s...)
				c.logText(s)
				c.changed.Broadcast()
			}
		})
		c.mu.Lock()
		c.used.In += a.In
		c.used.Out += a.Out
		if c.now != me {
			return
		}
		c.logEnd()
		said := Message{Role: "assistant", Text: string(t.text[start:]), Thoughts: a.Thoughts}

		if err != nil && ctx.Err() == nil {
			c.finish(err)
			return
		}
		if ctx.Err() != nil && err != nil || len(a.Calls) == 0 {
			if said.Text != "" {
				c.history = append(r.Messages, said)
			}
			if err != nil {
				c.logf("stopped", "")
			}
			c.finish(nil)
			return
		}

		said.Calls = a.Calls
		r.Messages = append(r.Messages, said)
		calls := c.ask(a.Calls, r.Tools)
		if len(c.calls) > 0 {
			t.end(nil) // reply pauses here, so its reader can act
			c.changed.Broadcast()
			for len(c.calls) > 0 && ctx.Err() == nil && c.now == me {
				c.changed.Wait()
			}
			if c.now != me {
				return
			}
		} else {
			t.newline()
		}
		for _, k := range calls {
			if !k.finished { // a model must hear about every call it made
				k.answer = "The user stopped this before it ran."
			}
			r.Messages = append(r.Messages, Message{Role: "tool", Text: k.answer, CallID: k.ID})
		}
		if ctx.Err() != nil {
			c.history = r.Messages
			c.logf("stopped", "")
			c.finish(nil)
			return
		}
	}
}

// finish ends the answer, for better or worse.
func (c *Conv) finish(err error) {
	if err != nil {
		c.logf("error", err.Error())
	}
	c.turn.end(err)
	c.now, c.calls = nil, nil
	c.changed.Broadcast()
}

// ask puts the model's requests in the call folder. Broken ones are
// answered at once.
func (c *Conv) ask(asked []ToolCall, tools []Tool) []*call {
	var all []*call
	for _, tc := range asked {
		k := &call{ToolCall: tc, n: c.nextCall}
		c.nextCall++
		all = append(all, k)
		args, err := tc.check(tools)
		if err != nil {
			k.finished, k.answer = true, "Error: "+err.Error()
			c.logf(fmt.Sprintf("call %d", k.n), "refused by llmfs: "+err.Error())
			continue
		}
		k.args = args
		c.calls = append(c.calls, k)
		c.logStart(fmt.Sprintf("call %d %s", k.n, k.Name))
		for i, a := range args {
			if i > 0 {
				c.logText("\n")
			}
			c.logText(a.name + ":\n" + a.text)
		}
		c.logEnd()
	}
	return all
}

// decide is a write to approve: yes, or no and perhaps a reason.
func (c *Conv) decide(k *call, s string) error {
	word, why, _ := strings.Cut(strings.TrimSpace(s), " ")
	if word != "no" && (word != "yes" || why != "") {
		return errors.New("write yes, or no and a reason")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Contains(c.calls, k) {
		return errCallOver
	}
	if k.decided {
		return errors.New("that is already decided")
	}
	k.decided, k.yes, k.why = true, word == "yes", strings.TrimSpace(why)
	if k.yes {
		c.logf(fmt.Sprintf("approved %d", k.n), "")
	} else {
		c.logf(fmt.Sprintf("refused %d", k.n), k.why)
		answer := "The user refused this. It did not run."
		if k.why != "" {
			answer += " They said: " + k.why
		}
		c.settle(k, answer)
	}
	c.changed.Broadcast()
	return nil
}

// decision is a read of approve, which waits for one.
func (c *Conv) decision(ctx context.Context, k *call) (string, error) {
	defer c.wakeOn(ctx)()
	c.mu.Lock()
	defer c.mu.Unlock()
	for !k.decided && slices.Contains(c.calls, k) && ctx.Err() == nil {
		c.changed.Wait()
	}
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case !k.decided:
		return "", errCallOver
	case k.yes:
		return "yes\n", nil
	}
	return strings.TrimSpace("no "+k.why) + "\n", nil
}

// openResult claims a call's result file. Without a yes there's no opening
// it, so nothing can skip the question by accident.
func (c *Conv) openResult(k *call) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !slices.Contains(c.calls, k):
		return errCallOver
	case !k.decided:
		return errors.New("not approved yet")
	case k.writing:
		return errors.New("result is already open")
	}
	k.writing = true
	c.writing++
	return nil
}

// openWeb claims a call's one web request, which a yes must come before.
func (c *Conv) openWeb(k *call) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !slices.Contains(c.calls, k):
		return errCallOver
	case webArg[k.Name] == "" || len(k.args) != 1 || k.args[0].name != webArg[k.Name]:
		return errors.New("this call isn't a web search or fetch")
	case !k.decided:
		return errors.New("not approved yet")
	case k.looked:
		return errors.New("that request was already made")
	}
	k.looked = true
	return nil
}

// closeResult gives the model its result, unless the writer vanished.
func (c *Conv) closeResult(k *call, s string, hungup bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k.writing = false
	c.writing--
	if !hungup && slices.Contains(c.calls, k) {
		c.logf(fmt.Sprintf("result %d", k.n), clean(s))
		c.settle(k, s)
	}
	c.changed.Broadcast()
}

// settle finishes a call. After the last one the model carries on, in a new
// turn for reply's next reader.
func (c *Conv) settle(k *call, answer string) {
	k.finished, k.answer = true, answer
	c.calls = slices.DeleteFunc(slices.Clone(c.calls), func(x *call) bool { return x == k })
	if len(c.calls) == 0 {
		c.turn = &turn{}
	}
}

// waitTurn is what opening reply gives: the turn to read. While someone has
// prompt or result open it waits, so `echo hi >prompt; cat reply` can't show
// the previous answer. nil means nothing has been asked.
func (c *Conv) waitTurn(ctx context.Context) (*turn, error) {
	defer c.wakeOn(ctx)()
	c.mu.Lock()
	defer c.mu.Unlock()
	for (c.prompting || c.writing > 0) && !c.closed && ctx.Err() == nil {
		c.changed.Wait()
	}
	if c.closed {
		return nil, errClosed
	}
	return c.turn, ctx.Err()
}

// readTurn reads the answer from off, waiting until there is something
// there. No bytes and no error means the answer is over.
func (c *Conv) readTurn(ctx context.Context, t *turn, off, n int) ([]byte, error) {
	defer c.wakeOn(ctx)()
	c.mu.Lock()
	defer c.mu.Unlock()
	for off >= len(t.text) && !t.done && ctx.Err() == nil {
		c.changed.Wait()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b := slice(t.text, off, n); len(b) > 0 {
		return b, nil
	}
	return nil, t.err
}

// wakeOn makes blocked readers look again when ctx is cancelled.
func (c *Conv) wakeOn(ctx context.Context) func() {
	stop := context.AfterFunc(ctx, func() {
		c.mu.Lock()
		c.changed.Broadcast()
		c.mu.Unlock()
	})
	return func() { stop() }
}

// command runs one line written to ctl. It reports whether the
// conversation should be removed.
func (c *Conv) command(line string) (remove bool, err error) {
	f := strings.Fields(line)
	if len(f) == 0 {
		return false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false, errClosed
	}
	want := 1
	if f[0] == "model" || f[0] == "budget" {
		want = 2
	}
	if len(f) != want {
		return false, fmt.Errorf("bad command: %s", line)
	}
	switch f[0] {
	case "model":
		if findModel(f[1]) == nil {
			return false, fmt.Errorf("no such model: %s", f[1])
		}
		c.model = f[1]
	case "budget":
		n, err := strconv.Atoi(f[1])
		if err != nil || n < 0 {
			return false, fmt.Errorf("budget must be a number of tokens, or 0 for no limit")
		}
		c.budget = n
	case "stop":
		if c.busy() {
			c.now.stop()
		}
	case "clear":
		c.abandon(errors.New("conversation was cleared"))
		c.turn, c.history, c.log = nil, nil, nil
	case "close":
		c.abandon(errClosed)
		c.closed = true
		remove = true
	default:
		return false, fmt.Errorf("unknown command: %s (try model, budget, stop, clear or close)", f[0])
	}
	c.changed.Broadcast()
	return remove, nil
}

// abandon ends a running answer; its readers get err.
func (c *Conv) abandon(err error) {
	if c.busy() {
		c.now.stop()
		c.turn.end(err)
		c.now, c.calls = nil, nil
	}
}

func (c *Conv) settings() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := "idle"
	switch {
	case len(c.calls) > 0:
		state = "waiting for call"
		for _, k := range c.calls {
			state += fmt.Sprintf(" %d", k.n)
		}
	case c.busy():
		state = "answering"
	case c.turn != nil && c.turn.err != nil:
		state = "error " + c.turn.err.Error()
	}
	return fmt.Sprintf("model %s\nbudget %d\nstate %s\n", c.model, c.budget, state)
}

func (c *Conv) usage() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprintf("in %d\nout %d\ntotal %d\n", c.used.In, c.used.Out, c.used.In+c.used.Out)
}

// The log is a heading per message, with its text indented by a tab, so
// nothing inside a message can pass for a heading.

func (c *Conv) logStart(who string) { c.log = append(c.log, who+"\n\t"...) }
func (c *Conv) logText(s string) {
	c.log = append(c.log, strings.ReplaceAll(s, "\n", "\n\t")...)
}
func (c *Conv) logEnd() { c.log = append(bytes.TrimRight(c.log, "\n\t"), '\n') }
func (c *Conv) logf(who, s string) {
	c.logStart(who)
	c.logText(s)
	c.logEnd()
}

// slice is b[off:off+n], cut to what exists, copied.
func slice(b []byte, off, n int) []byte {
	if off < 0 || off >= len(b) {
		return nil
	}
	return append([]byte(nil), b[off:min(len(b), off+n)]...)
}
