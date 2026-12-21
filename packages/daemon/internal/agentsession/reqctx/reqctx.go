// Package reqctx builds each model request of a session from its log, and the window items the
// compaction methods soft and shake open the next context window with.
//
// A request is the window's head (the role prompt, the rules and the skills index as one system
// prompt, and the tools), recorded in the checkpoint that opened the window, then the newest
// checkpoint rendered for the target model, then the events after the seq it covers.
// Within a window a request only grows at its end, so a provider's prompt cache holds: nothing
// earlier is rewritten, a document change is a tool call at the end, and the head is built again
// only when a new checkpoint opens a window.
//
// The window keeps relative frame references in the log, not base64 image data. Only a vision
// request renders the bytes as images; a text request points to the covered history instead.
package reqctx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

// Head is the part of every request of a window that comes from no event: the agent's role prompt,
// the rules and the skills index.
type Head struct {
	Role   string
	Rules  []string
	Skills []agentdef.Skill
}

// System is the head as one system prompt.
func (h Head) System() string {
	parts := []string{strings.TrimSpace(h.Role)}
	for _, rule := range h.Rules {
		if rule = strings.TrimSpace(rule); rule != "" {
			parts = append(parts, rule)
		}
	}
	if len(h.Skills) > 0 {
		var b strings.Builder
		b.WriteString("# Skills\n\nRead a skill's file before you do the work it is for.\n")
		for _, s := range h.Skills {
			fmt.Fprintf(&b, "\n- %s: %s (%s)", s.Name, s.Description, s.Path)
		}
		parts = append(parts, b.String())
	}
	return strings.Join(parts, "\n\n")
}

// Window is one context window of a session's log: the checkpoint that opened it (nil for the
// first window) and the events after the seq it covers, in order.
type Window struct {
	Checkpoint        *event.Checkpoint
	Events            []event.Event
	checkpointSeq     int64
	checkpointSession uuid.UUID
	CheckpointRaw     []byte
	frameURLs         []string
	// A window built as a literal has events without decoded bodies; match a body by sequence before using it.
	bodies []body
}

type body struct {
	seq    int64
	input  *event.Input
	reply  *event.ModelReply
	result *event.ToolResult
	err    error
}

var decodes atomic.Int64

// DecodeCount returns the process-wide count of request-window body decodes for regression tests.
func DecodeCount() int64 { return decodes.Load() }

func decodeBody(ev event.Event) body {
	b := body{seq: ev.Seq}
	switch ev.Kind {
	case event.KindInput:
		decodes.Add(1)
		in, err := event.Decode[event.Input](ev.Body)
		b.input, b.err = &in, err
	case event.KindModelReply:
		decodes.Add(1)
		reply, err := event.Decode[event.ModelReply](ev.Body)
		b.reply, b.err = &reply, err
	case event.KindToolResult:
		decodes.Add(1)
		result, err := event.Decode[event.ToolResult](ev.Body)
		b.result, b.err = &result, err
	}
	return b
}

// Append keeps the decoded body alongside ev for later requests.
func (w *Window) Append(ev event.Event) {
	for i := len(w.bodies); i < len(w.Events); i++ {
		w.bodies = append(w.bodies, decodeBody(w.Events[i]))
	}
	w.bodies = append(w.bodies[:len(w.Events)], decodeBody(ev))
	w.Events = append(w.Events, ev)
}

func (w Window) body(i int) body {
	ev := w.Events[i]
	if i < len(w.bodies) && w.bodies[i].seq == ev.Seq {
		return w.bodies[i]
	}
	return decodeBody(ev)
}

// WindowOf is the window the checkpoint event cp opens, out of events that hold every event after
// the seq it covers. Other checkpoints and events at or before that seq are left out.
func WindowOf(cp event.Event, events []event.Event) (Window, error) {
	body, err := event.Decode[event.Checkpoint](cp.Body)
	if err != nil {
		return Window{}, err
	}
	w := Window{Checkpoint: &body, checkpointSeq: cp.Seq, checkpointSession: cp.Session, CheckpointRaw: cp.Raw}
	for _, ev := range events {
		if ev.Seq > body.CoversToSeq && ev.Kind != event.KindCheckpoint {
			w.Append(ev)
		}
	}
	return w, nil
}

// Resume is the window a driver resumes a session in, from what a load of its log read: the newest
// checkpoint (nil for none) and the events after the seq it covers. With no checkpoint, it is the
// first window.
func Resume(checkpoint *event.Event, tail []event.Event) (Window, error) {
	if checkpoint == nil {
		w := Window{Events: tail, bodies: make([]body, len(tail))}
		for i, ev := range tail {
			w.bodies[i] = decodeBody(ev)
		}
		return w, nil
	}
	return WindowOf(*checkpoint, tail)
}

// Target is the model a request is for. A reply's opaque items (thinking signatures, encrypted
// reasoning) go back only to the provider, API kind and model that wrote them.
type Target struct {
	Provider string
	API      agentloop.Kind
	Model    string
	Vision   bool
}

// WindowHead is the head a window opens with: h as one system prompt, and the tools, with a digest
// of both. The driver records it in the checkpoint that opens the window (the session's open
// checkpoint, or a compaction's), so it is built again only at a window boundary: a definition or
// skill file that changes within a window changes no request of it.
func WindowHead(h Head, tools []agentloop.ToolSpec) event.WindowHead {
	head := event.WindowHead{SystemPrompt: h.System(), Tools: make([]event.ToolSpec, len(tools))}
	for i, t := range tools {
		head.Tools[i] = event.ToolSpec{Name: t.Name, Description: t.Description, Schema: t.Schema}
	}
	data, _ := json.Marshal(struct {
		SystemPrompt string           `json:"system_prompt"`
		Tools        []event.ToolSpec `json:"tools"`
	}{head.SystemPrompt, head.Tools})
	sum := sha256.Sum256(data)
	head.Digest = hex.EncodeToString(sum[:])
	return head
}

// Build is the request a model call of the window sends to target. Its system prompt and tools are
// the window's head, from the checkpoint that opened the window; current, the head a window would
// open with now, serves only a window whose checkpoint records none. Its history is the previous
// request's messages, up to the newest reply, and its input what was added since.
func Build(current event.WindowHead, w Window, target Target) (modelcall.Request, error) {
	head := current
	if w.Checkpoint != nil && w.Checkpoint.WindowHead != nil {
		head = *w.Checkpoint.WindowHead
	}
	var native bool
	var opening []event.Item
	if w.Checkpoint != nil {
		var vision bool
		native, vision = Readable(*w.Checkpoint, target)
		var err error
		opening, err = w.checkpointItems(vision, native)
		if err != nil {
			return modelcall.Request{}, err
		}
	}
	items, err := items(w, target, opening)
	if err != nil {
		return modelcall.Request{}, err
	}
	msgs, err := modelcall.Messages(items)
	if err != nil {
		return modelcall.Request{}, err
	}
	if native {
		block, err := remoteBlock(target.API, w.CheckpointRaw)
		if err != nil {
			return modelcall.Request{}, fmt.Errorf("checkpoint seq %d: %w", w.checkpointSeq, err)
		}
		msgs = slices.Insert(msgs, 0, agentloop.Message{Role: agentloop.Assistant, Blocks: []agentloop.Block{block}})
	}
	split := 0
	if native {
		split = 1
	}
	for i := len(msgs) - 1; i >= split; i-- {
		if msgs[i].Role == agentloop.Assistant {
			split = i
			break
		}
	}
	tools := make([]agentloop.ToolSpec, len(head.Tools))
	for i, t := range head.Tools {
		tools[i] = agentloop.ToolSpec{Name: t.Name, Description: t.Description, Schema: t.Schema}
	}
	return modelcall.Request{System: head.SystemPrompt, History: msgs[:split:split], Input: msgs[split:], Tools: tools}, nil
}

// noResult answers a call the log holds no result for once its reply is over, as one its turn's
// cancel stopped before it ran: every provider needs an answer for each call.
const noResult = "No result was recorded for this call: it did not run to its end."

// Items is the window as Open Responses items: the checkpoint's window items, then each event's in
// order. A failed attempt adds nothing. A reply's opaque items are kept only for the target
// provider, API kind and model. An input that committed after a reply's request was built (above its request_seq)
// follows that reply, which never saw it. Each call's output follows the reply that made it, before
// any input that arrived while the reply's calls ran, since a provider reads a call's answer in the
// message right after it.
func Items(w Window, target Target) ([]event.Item, error) {
	var opening []event.Item
	if cp := w.Checkpoint; cp != nil {
		opening = make([]event.Item, 0, len(cp.WindowItems)+len(cp.AfterItems))
		opening = append(opening, cp.WindowItems...)
		opening = append(opening, cp.AfterItems...)
	}
	return items(w, target, opening)
}

func items(w Window, target Target, out []event.Item) ([]event.Item, error) {
	var deferred []event.Item
	var pending []string
	answer := func(callID string) bool {
		for i, id := range pending {
			if id == callID {
				pending = append(pending[:i], pending[i+1:]...)
				return true
			}
		}
		return false
	}
	settle := func() {
		for _, id := range pending {
			out = append(out, modelcall.ResultItem(id, event.StatusError, event.TextResult(noResult, true)))
		}
		pending = nil
		out = append(out, deferred...)
		deferred = nil
	}
	order, err := placeInputs(w)
	if err != nil {
		return nil, err
	}
	for _, i := range order {
		ev, b := w.Events[i], w.body(i)
		if b.err != nil {
			return nil, fmt.Errorf("seq %d: %w", ev.Seq, b.err)
		}
		switch ev.Kind {
		case event.KindInput:
			in := b.input
			if len(pending) > 0 {
				deferred = append(deferred, in.Items...)
			} else {
				out = append(out, in.Items...)
			}
		case event.KindModelReply:
			reply := b.reply
			if reply.Fault != nil {
				continue
			}
			settle()
			replay := reply.Provider == target.Provider && reply.API == string(target.API) && reply.Model == target.Model
			for _, item := range reply.Items {
				switch item.Type {
				case event.ItemReasoning, modelcall.ItemAnthropicThinking, modelcall.ItemAnthropicRedactedThinking:
					if !replay {
						continue
					}
				case event.ItemFunctionCall:
					pending = append(pending, item.CallID)
				case event.ItemFunctionCallOutput:
					answer(item.CallID)
				}
				out = append(out, item)
			}
		case event.KindToolResult:
			r := b.result
			if !answer(r.CallID) {
				continue
			}
			item := modelcall.ResultItem(r.CallID, r.Status, r.Result)
			item.ID = resultID(ev.Seq)
			out = append(out, item)
			if len(pending) == 0 {
				settle()
			}
		}
	}
	settle()
	return out, nil
}

// placeInputs orders the window's events by index, moving each input that committed
// after a model request was built to just after that reply. The input's seq is below the reply's
// only because the reply is written once its stream ends. A reply records the highest seq its
// request held (request_seq); a failed attempt's reply adds nothing, so the next answered one
// decides.
func placeInputs(w Window) ([]int, error) {
	events := w.Events
	answered := make([]bool, len(events))
	nextRequestSeq := make([]int64, len(events))
	next := int64(0)
	for i := len(events) - 1; i >= 0; i-- {
		nextRequestSeq[i] = next
		if events[i].Kind != event.KindModelReply {
			continue
		}
		b := w.body(i)
		if b.err != nil {
			return nil, fmt.Errorf("seq %d: %w", events[i].Seq, b.err)
		}
		if b.reply.Fault == nil {
			answered[i] = true
			next = b.reply.RequestSeq
		}
	}
	out := make([]int, 0, len(events))
	var held []int
	for i, ev := range events {
		if ev.Kind == event.KindInput && nextRequestSeq[i] > 0 && ev.Seq > nextRequestSeq[i] {
			held = append(held, i)
			continue
		}
		out = append(out, i)
		if answered[i] {
			out = append(out, held...)
			held = nil
		}
	}
	return out, nil
}

// A call output item built from a tool_result event carries the event's seq as its id, so a later
// shake can point the model at the original output.
const resultIDPrefix = "seq-"

func resultID(seq int64) string { return resultIDPrefix + strconv.FormatInt(seq, 10) }

func resultSeq(item event.Item) (int64, bool) {
	rest, ok := strings.CutPrefix(item.ID, resultIDPrefix)
	if !ok {
		return 0, false
	}
	seq, err := strconv.ParseInt(rest, 10, 64)
	return seq, err == nil
}
