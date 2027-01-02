package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolargs"
)

type taskArgs struct {
	Agent    string   `json:"agent"`
	Fork     bool     `json:"fork"`
	Task     string   `json:"task"`
	Tools    []string `json:"tools"`
	Detached bool     `json:"detached"`
}

func (a taskArgs) Missing() string {
	return firstOf(when(!a.Fork && a.Agent == "", "agent"), when(a.Task == "", "task"))
}

func checkTask(args json.RawMessage) (taskArgs, error) {
	a, err := toolargs.Decode[taskArgs](args)
	if a.Fork && a.Agent != "" {
		return a, fmt.Errorf("a forked subagent runs this session's agent; leave agent empty")
	}
	return a, err
}

type notesArgs struct {
	Text *string `json:"text"`
}

func (a notesArgs) Missing() string { return when(a.Text == nil, "text") }

type historyArgs struct {
	FromSeq   int64  `json:"from_seq"`
	ToSeq     int64  `json:"to_seq"`
	CallID    string `json:"call_id"`
	FromChunk int    `json:"from_chunk"`
	ToChunk   int    `json:"to_chunk"`
}

func (a historyArgs) Missing() string {
	if a.CallID != "" {
		return when(a.ToChunk <= a.FromChunk, "to_chunk past from_chunk")
	}
	return firstOf(when(a.FromSeq < 1, "from_seq"), when(a.ToSeq < a.FromSeq, "to_seq at or past from_seq"))
}

// Session is what the driver-side tools need of the driver that runs them for one session.
type Session interface {
	StartChild(ctx context.Context, c Child, start func() error) (uuid.UUID, error)
	SaveNotes(ctx context.Context, text string) error
	// Range reads this session's events and inherited events from <= seq <= to, in order.
	Range(ctx context.Context, from, to int64) ([]event.Event, error)
	// Abandoned returns the seqs of events off the session's current line, in order, excluding checkpoints.
	Abandoned(ctx context.Context, from, to int64) ([]int64, error)
	// Chunks reads the exact bytes of call's output chunks from <= n < to.
	Chunks(ctx context.Context, callID string, from, to int) ([]byte, error)
}

// Child is a child session a task call starts: its key (the task call's id, so a driver that runs
// the call again after a crash finds the child it created), its agent (empty for a fork, which runs
// the parent's agent) and task, its tools, already narrowed to the parent's, its recursion limit,
// one less than the parent's, and whether it outlives its parent's close.
type Child struct {
	Key        string
	Agent      string
	Fork       bool
	Task       string
	Tools      []string
	NamedTools bool
	Depth      int
	Detached   bool
}

// Env is the session a driver-side call runs for: the tools it holds, its recursion limit, and the
// logger that takes what a compiled-in call reports beside its result (nil is slog.Default()).
type Env struct {
	SessionID  uuid.UUID
	Turn       int
	Tools      []string
	Depth      int
	MCPAliases map[string]string
	Logger     *slog.Logger
}

const (
	historyEvents    = 200
	historyBytes     = 64 << 10
	historyEventText = 8 << 10
	historyChunks    = 1
)

// DriverResult distinguishes a harness refusal from a tool's execution error. Status is set only
// for a call that did not end by itself, StatusTimeout; else IsError decides between ok and error.
type DriverResult struct {
	event.CallToolResult
	Refused bool
	Status  event.ResultStatus
}

// Invocation identifies a compiled-in call by its session and its planned call id.
type Invocation struct {
	SessionID uuid.UUID
	Turn      int
	CallID    string
}

type invocationKey struct{}

// InvocationFrom reads the identity provided by the driver, not by tool arguments.
func InvocationFrom(ctx context.Context) (Invocation, bool) {
	in, ok := ctx.Value(invocationKey{}).(Invocation)
	return in, ok
}

// RunDriver runs a log tool, or a compiled-in tool's Run under its deadline (runCompiled). Only a
// refusal by the harness sets Refused; a tool that ran can still return IsError.
// A Go error is a session failure, such as a lost lease.
func (r *Registry) RunDriver(ctx context.Context, s Session, env Env, start func() error, callID, name string, args json.RawMessage) (DriverResult, error) {
	refuse := func(err error) (DriverResult, error) {
		return DriverResult{CallToolResult: event.TextResult(fmt.Sprintf("%s: %v", name, err), true), Refused: true}, nil
	}
	if t, ok := r.Lookup(name); ok && t.Run != nil {
		if err := start(); err != nil {
			return DriverResult{}, err
		}
		ctx = context.WithValue(ctx, invocationKey{}, Invocation{SessionID: env.SessionID, Turn: env.Turn, CallID: callID})
		return runCompiled(ctx, env, t, args)
	}
	switch name {
	case Task:
		a, err := checkTask(args)
		if err != nil {
			return refuse(err)
		}
		if env.Depth <= 0 {
			return refuse(fmt.Errorf("this session's recursion limit allows no subagent"))
		}
		granted, err := narrow(env.Tools, a.Tools, env.MCPAliases)
		if err != nil {
			return refuse(err)
		}
		id, err := s.StartChild(ctx, Child{Key: callID, Agent: a.Agent, Fork: a.Fork, Task: a.Task,
			Tools: granted, NamedTools: a.Tools != nil, Depth: env.Depth - 1, Detached: a.Detached}, start)
		if err != nil {
			return DriverResult{}, err
		}
		return DriverResult{CallToolResult: TaskStartedResult(id, a.Agent, a.Fork)}, nil
	case Notes:
		a, err := toolargs.Decode[notesArgs](args)
		if err != nil {
			return refuse(err)
		}
		if err := start(); err != nil {
			return DriverResult{}, err
		}
		if err := s.SaveNotes(ctx, *a.Text); err != nil {
			return DriverResult{}, err
		}
		return DriverResult{CallToolResult: event.TextResult(fmt.Sprintf("Saved the notes document (%d bytes).", len(*a.Text)), false)}, nil
	case History:
		a, err := toolargs.Decode[historyArgs](args)
		if err != nil {
			return refuse(err)
		}
		if err := start(); err != nil {
			return DriverResult{}, err
		}
		if a.CallID != "" {
			to := min(a.ToChunk, a.FromChunk+historyChunks)
			data, err := s.Chunks(ctx, a.CallID, a.FromChunk, to)
			if err != nil {
				return DriverResult{}, err
			}
			text := event.ValidText(data)
			if to < a.ToChunk {
				text += fmt.Sprintf("\n[read on from chunk %d]\n", to)
			}
			return DriverResult{CallToolResult: event.TextResult(text, false)}, nil
		}
		to := a.FromSeq + min(a.ToSeq-a.FromSeq, historyEvents)
		events, err := s.Range(ctx, a.FromSeq, to)
		if err != nil {
			return DriverResult{}, err
		}
		var next int64
		if len(events) > historyEvents {
			next = events[historyEvents].Seq
			events = events[:historyEvents]
		} else if len(events) == historyEvents && events[len(events)-1].Seq < a.ToSeq {
			next = events[len(events)-1].Seq + 1
		}
		var abandoned []int64
		if len(events) != 0 {
			abandoned, err = s.Abandoned(ctx, events[0].Seq, events[len(events)-1].Seq)
			if err != nil {
				return DriverResult{}, err
			}
		}
		return DriverResult{CallToolResult: event.TextResult(renderHistory(events, abandoned, next), false)}, nil
	}
	return refuse(fmt.Errorf("no driver tool %q", name))
}

func runCompiled(ctx context.Context, env Env, t Tool, args json.RawMessage) (DriverResult, error) {
	logger := env.Logger
	if logger == nil {
		logger = slog.Default()
	}
	callCtx, cancel := context.WithTimeout(ctx, t.Deadline)
	defer cancel()
	type outcome struct {
		result   event.CallToolResult
		err      error
		panicked bool
	}
	done := make(chan outcome, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				logger.Error("tools: a compiled-in tool panicked", "tool", t.Name, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				done <- outcome{result: event.TextResult(fmt.Sprintf("%s failed: the tool panicked: %v", t.Name, p), true), panicked: true}
			}
		}()
		result, err := t.Run(callCtx, args)
		done <- outcome{result: result, err: err}
	}()
	select {
	case o := <-done:
		if o.err == nil || ctx.Err() != nil || callCtx.Err() == nil {
			return DriverResult{CallToolResult: o.result}, o.err
		}
	case <-callCtx.Done():
		if ctx.Err() != nil {
			return DriverResult{}, ctx.Err()
		}
		go func() {
			if o := <-done; !o.panicked {
				logger.Warn("tools: a compiled-in tool returned after its deadline; its result was dropped", "tool", t.Name, "deadline", t.Deadline, "error", o.err)
			}
		}()
	}
	return DriverResult{CallToolResult: event.TextResult(fmt.Sprintf("%s did not finish within its deadline of %s, so the harness stopped it.", t.Name, t.Deadline), true),
		Status: event.StatusTimeout}, nil
}

// TaskStartedResult reports a child once its task input is durable.
func TaskStartedResult(id uuid.UUID, agent string, fork bool) event.CallToolResult {
	if fork {
		agent = "this session's agent"
	} else {
		agent = "agent " + agent
	}
	return event.TextResult(fmt.Sprintf("Started the subagent %s (%s). Its final message wakes this session when it ends.", id, agent), false)
}

const abandonedNote = "Events marked [abandoned] are on a branch this session was rewound away from.\n"

// renderHistory bounds the entire response, including the explanation and any continuation.
func renderHistory(events []event.Event, abandoned []int64, next int64) string {
	if len(events) == 0 {
		return "The log holds no event in that range.\n"
	}
	const cursorMax = len("[read on from seq 9223372036854775807]\n")
	var b strings.Builder
	explained := false
	for i, ev := range events {
		for len(abandoned) != 0 && abandoned[0] < ev.Seq {
			abandoned = abandoned[1:]
		}
		mark, header := "", ""
		if len(abandoned) != 0 && abandoned[0] == ev.Seq {
			mark = " [abandoned]"
			if !explained {
				header = abandonedNote + "\n"
			}
		}
		entry := fmt.Sprintf("seq %d %s by %s at %s%s\n%s\n\n", ev.Seq, ev.Kind, ev.Author, ev.At.UTC().Format("2006-01-02T15:04:05Z"), mark, event.ValidText(clip(describe(ev))))
		room := historyBytes
		if i+1 < len(events) || next != 0 {
			room -= cursorMax
		}
		if b.Len()+len(header)+len(entry) > room {
			next = ev.Seq
			break
		}
		if header != "" {
			b.WriteString(header)
			explained = true
		}
		b.WriteString(entry)
	}
	if next != 0 {
		fmt.Fprintf(&b, "[read on from seq %d]\n", next)
	}
	return b.String()
}

func clip(s string) string {
	if len(s) <= historyEventText {
		return s
	}
	return s[:historyEventText/2] + fmt.Sprintf("\n[… %d bytes …]\n", len(s)-historyEventText) + s[len(s)-historyEventText/2:]
}

func describe(ev event.Event) string {
	switch ev.Kind {
	case event.KindInput:
		if in, err := event.Decode[event.Input](ev.Body); err == nil {
			return itemsText(in.Items)
		}
	case event.KindModelReply:
		if r, err := event.Decode[event.ModelReply](ev.Body); err == nil {
			if r.Fault != nil {
				return fmt.Sprintf("%s/%s failed: %s", r.Provider, r.Model, r.Fault.Detail)
			}
			return fmt.Sprintf("%s/%s:\n%s", r.Provider, r.Model, itemsText(r.Items))
		}
	case event.KindToolResult:
		if r, err := event.Decode[event.ToolResult](ev.Body); err == nil {
			var b strings.Builder
			fmt.Fprintf(&b, "%s %s", r.CallID, r.Status)
			if ref := r.OutputRef; ref != nil {
				fmt.Fprintf(&b, " (exact output: call_id %s, chunks %d to %d", r.CallID, ref.From, ref.To)
				if ref.Omitted > 0 {
					fmt.Fprintf(&b, "; the log does not keep the %d bytes after them", ref.Omitted)
				}
				b.WriteString(")")
			}
			for _, c := range r.Result.Content {
				b.WriteString("\n" + c.Text)
			}
			return b.String()
		}
	case event.KindDocRevision:
		if d, err := event.Decode[event.DocRevision](ev.Body); err == nil {
			return d.Doc + ":\n" + d.Text
		}
	}
	return string(ev.Body)
}

func itemsText(items []event.Item) string {
	var b strings.Builder
	for _, item := range items {
		switch item.Type {
		case event.ItemFunctionCall:
			fmt.Fprintf(&b, "call %s %s(%s)\n", item.CallID, item.Name, item.Arguments)
		case event.ItemFunctionCallOutput:
			fmt.Fprintf(&b, "output of %s: %s\n", item.CallID, partsText(item.Output))
		case event.ItemMessage:
			fmt.Fprintf(&b, "%s: %s\n", item.Role, partsText(item.Content))
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func partsText(parts event.Parts) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text + p.Refusal)
	}
	return b.String()
}
