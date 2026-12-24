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
	Task     string   `json:"task"`
	Tools    []string `json:"tools"`
	Detached bool     `json:"detached"`
}

func (a taskArgs) Missing() string {
	return firstOf(when(a.Agent == "", "agent"), when(a.Task == "", "task"))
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
	// StartChild validates the child, calls start, then creates the session and returns its id.
	StartChild(ctx context.Context, c Child, start func() error) (uuid.UUID, error)
	// SaveNotes writes a revision of the session's notes document, fenced by the driver's lease.
	SaveNotes(ctx context.Context, text string) error
	// Range reads the session's events from <= seq <= to, in order.
	Range(ctx context.Context, from, to int64) ([]event.Event, error)
	// Chunks reads the exact bytes of call's output chunks from <= n < to.
	Chunks(ctx context.Context, callID string, from, to int) ([]byte, error)
}

// Child is a child session a task call starts: its key (the task call's id, so a driver that runs
// the call again after a crash finds the child it created), its agent and task, its tools, already
// narrowed to the parent's, its recursion limit, one less than the parent's, and whether it
// outlives its parent's close.
type Child struct {
	Key      string
	Agent    string
	Task     string
	Tools    []string
	Depth    int
	Detached bool
}

// Env is the session a driver-side call runs for: the tools it holds, its recursion limit, and the
// logger that takes what a compiled-in call reports beside its result (nil is slog.Default()).
type Env struct {
	Tools  []string
	Depth  int
	Logger *slog.Logger
}

// History's bounds: the most events one call reads, the most text it answers, the most of one
// event's text it shows, and the most output chunks (64 KiB each) one call reads.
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
		return runCompiled(ctx, env, t, args)
	}
	switch name {
	case Task:
		a, err := toolargs.Decode[taskArgs](args)
		if err != nil {
			return refuse(err)
		}
		if env.Depth <= 0 {
			return refuse(fmt.Errorf("this session's recursion limit allows no subagent"))
		}
		granted, err := Narrow(env.Tools, a.Tools)
		if err != nil {
			return refuse(err)
		}
		id, err := s.StartChild(ctx, Child{Key: callID, Agent: a.Agent, Task: a.Task, Tools: granted, Depth: env.Depth - 1, Detached: a.Detached}, start)
		if err != nil {
			return DriverResult{}, err
		}
		return DriverResult{CallToolResult: event.TextResult(fmt.Sprintf("Started the subagent %s (agent %s). Its final message wakes this session when it ends.", id, a.Agent), false)}, nil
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
		to := min(a.ToSeq, a.FromSeq+historyEvents-1)
		events, err := s.Range(ctx, a.FromSeq, to)
		if err != nil {
			return DriverResult{}, err
		}
		return DriverResult{CallToolResult: event.TextResult(renderHistory(events, a.ToSeq), false)}, nil
	}
	return refuse(fmt.Errorf("no driver tool %q", name))
}

// runCompiled runs a compiled-in tool's Run on a goroutine of its own, so neither a panic nor a
// Run that outlives its deadline reaches the session's loop. A panic is the call's error result.
// At the tool's deadline the call's context is cancelled and the call answers StatusTimeout at
// once; a Run that ignores its context is left to return by itself, and what it returns then is
// logged and dropped. A Go error is the session's failure, as from any driver-side tool, unless the
// tool returned it after its own deadline passed.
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

// renderHistory is events as text the model reads, cut where it would pass historyBytes, with a
// line that says where to read on.
func renderHistory(events []event.Event, wanted int64) string {
	var b strings.Builder
	last := int64(0)
	for _, ev := range events {
		entry := fmt.Sprintf("seq %d %s by %s at %s\n%s\n\n", ev.Seq, ev.Kind, ev.Author, ev.At.UTC().Format("2006-01-02T15:04:05Z"), clip(describe(ev)))
		if b.Len()+len(entry) > historyBytes && b.Len() > 0 {
			break
		}
		b.WriteString(entry)
		last = ev.Seq
	}
	switch {
	case len(events) == 0:
		b.WriteString("The log holds no event in that range.\n")
	case last < wanted:
		fmt.Fprintf(&b, "[read on from seq %d]\n", last+1)
	}
	return b.String()
}

func clip(s string) string {
	if len(s) <= historyEventText {
		return s
	}
	return s[:historyEventText/2] + fmt.Sprintf("\n[… %d bytes …]\n", len(s)-historyEventText) + s[len(s)-historyEventText/2:]
}

// describe is one event's body as text: messages and calls as they read, a result's content and
// where its exact output is, and any other body as its JSON.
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
