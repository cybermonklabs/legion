package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

type taskArgs struct {
	Agent    string   `json:"agent"`
	Fork     bool     `json:"fork"`
	Task     string   `json:"task"`
	Tools    []string `json:"tools"`
	Detached bool     `json:"detached"`
}

func (a taskArgs) missing() string {
	return firstOf(when(!a.Fork && a.Agent == "", "agent"), when(a.Task == "", "task"))
}

func checkTask(args json.RawMessage) (taskArgs, error) {
	a, err := decodeArgs[taskArgs](args)
	if err != nil {
		return a, err
	}
	if a.Fork && a.Agent != "" {
		return a, fmt.Errorf("a forked subagent runs this session's agent; leave agent empty")
	}
	return a, checkRequired(a)
}

type notesArgs struct {
	Text *string `json:"text"`
}

func (a notesArgs) missing() string { return when(a.Text == nil, "text") }

type historyArgs struct {
	FromSeq   int64  `json:"from_seq"`
	ToSeq     int64  `json:"to_seq"`
	CallID    string `json:"call_id"`
	FromChunk int    `json:"from_chunk"`
	ToChunk   int    `json:"to_chunk"`
}

func (a historyArgs) missing() string {
	if a.CallID != "" {
		return when(a.ToChunk <= a.FromChunk, "to_chunk past from_chunk")
	}
	return firstOf(when(a.FromSeq < 1, "from_seq"), when(a.ToSeq < a.FromSeq, "to_seq at or past from_seq"))
}

// Session is what the driver-side tools need of the driver that runs them for one session.
type Session interface {
	// StartChild creates the child session and answers its id at once.
	StartChild(ctx context.Context, c Child) (uuid.UUID, error)
	// SaveNotes writes a revision of the session's notes document, fenced by the driver's lease.
	SaveNotes(ctx context.Context, text string) error
	// Range reads this session's events and inherited events from <= seq <= to, in order.
	Range(ctx context.Context, from, to int64) ([]event.Event, error)
	// Abandoned returns the seqs of events off the session's current line, in order, excluding checkpoints.
	Abandoned(ctx context.Context, from, to int64) ([]int64, error)
	// Chunks reads the exact bytes of call's output chunks from <= n < to.
	Chunks(ctx context.Context, callID string, from, to int) ([]byte, error)
}

// Child is a child session a task call starts: its key (the task call's id, so a driver that runs
// the call again after a crash finds the child it created), its task, its tools, already narrowed
// to the parent's, its recursion limit, and whether it outlives its parent's close. A fork runs the
// parent's agent instead of naming a separate definition.
type Child struct {
	Key      string
	Agent    string
	Fork     bool
	Task     string
	Tools    []string
	Depth    int
	Detached bool
}

// Env is the session a driver-side call runs for: the tools it holds and its recursion limit.
type Env struct {
	Tools []string
	Depth int
}

// History's bounds: the most events one call reads, the most text it answers, the most of one
// event's text it shows, and the most output chunks (64 KiB each) one call reads.
const (
	historyEvents    = 200
	historyBytes     = 64 << 10
	historyEventText = 8 << 10
	historyChunks    = 1
)

// RunDriver runs the driver-side call callID: a log tool here, a compiled-in tool through its Run.
// A refusal the model should read is a result with isError; an error is the session's failure, such
// as a lost lease, which ends the turn rather than answer it.
func (r *Registry) RunDriver(ctx context.Context, s Session, env Env, callID, name string, args json.RawMessage) (event.CallToolResult, error) {
	refuse := func(err error) (event.CallToolResult, error) {
		return event.TextResult(fmt.Sprintf("%s: %v", name, err), true), nil
	}
	if t, ok := r.Lookup(name); ok && t.Run != nil {
		return t.Run(ctx, args)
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
		granted, err := Narrow(env.Tools, a.Tools)
		if err != nil {
			return refuse(err)
		}
		id, err := s.StartChild(ctx, Child{Key: callID, Agent: a.Agent, Fork: a.Fork, Task: a.Task, Tools: granted, Depth: env.Depth - 1, Detached: a.Detached})
		if err != nil {
			return event.CallToolResult{}, err
		}
		agent := "this session's agent"
		if !a.Fork {
			agent = "agent " + a.Agent
		}
		return event.TextResult(fmt.Sprintf("Started the subagent %s (%s). Its final message wakes this session when it ends.", id, agent), false), nil
	case Notes:
		a, err := decode[notesArgs](args)
		if err != nil {
			return refuse(err)
		}
		if err := s.SaveNotes(ctx, *a.Text); err != nil {
			return event.CallToolResult{}, err
		}
		return event.TextResult(fmt.Sprintf("Saved the notes document (%d bytes).", len(*a.Text)), false), nil
	case History:
		a, err := decode[historyArgs](args)
		if err != nil {
			return refuse(err)
		}
		if a.CallID != "" {
			to := min(a.ToChunk, a.FromChunk+historyChunks)
			data, err := s.Chunks(ctx, a.CallID, a.FromChunk, to)
			if err != nil {
				return event.CallToolResult{}, err
			}
			text := event.ValidText(data)
			if to < a.ToChunk {
				text += fmt.Sprintf("\n[read on from chunk %d]\n", to)
			}
			return event.TextResult(text, false), nil
		}
		to := a.FromSeq + min(a.ToSeq-a.FromSeq, historyEvents-1)
		events, err := s.Range(ctx, a.FromSeq, to)
		if err != nil {
			return event.CallToolResult{}, err
		}
		var abandoned []int64
		if len(events) != 0 {
			abandoned, err = s.Abandoned(ctx, events[0].Seq, events[len(events)-1].Seq)
			if err != nil {
				return event.CallToolResult{}, err
			}
		}
		return event.TextResult(renderHistory(events, abandoned, a.ToSeq), false), nil
	}
	return refuse(fmt.Errorf("no driver tool %q", name))
}

// renderHistory is events as text the model reads, cut where it would pass historyBytes, with a
// line that says where to read on.
func renderHistory(events []event.Event, abandoned []int64, wanted int64) string {
	const explanation = "Events marked [abandoned] are on a branch this session was rewound away from.\n"
	var b strings.Builder
	last := int64(0)
	explained := false
	for _, ev := range events {
		for len(abandoned) != 0 && abandoned[0] < ev.Seq {
			abandoned = abandoned[1:]
		}
		mark, header := "", ""
		if len(abandoned) != 0 && abandoned[0] == ev.Seq {
			mark = " [abandoned]"
			if !explained {
				header = explanation + "\n"
			}
		}
		entry := fmt.Sprintf("seq %d %s by %s at %s%s\n%s\n\n", ev.Seq, ev.Kind, ev.Author, ev.At.UTC().Format("2006-01-02T15:04:05Z"), mark, clip(describe(ev)))
		if b.Len()+len(header)+len(entry) > historyBytes && b.Len() > 0 {
			break
		}
		if header != "" {
			b.WriteString(header)
			explained = true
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
			if r.OutputRef != nil {
				fmt.Fprintf(&b, " (exact output: call_id %s, chunks %d to %d)", r.CallID, r.OutputRef.From, r.OutputRef.To)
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
