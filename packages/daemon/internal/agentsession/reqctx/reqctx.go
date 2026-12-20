// Package reqctx builds each model request of a session from its log, and the window items the
// compaction methods soft and shake open the next context window with.
//
// A request is the head, fixed for the window (the role prompt, the rules and the skills index),
// then the newest checkpoint's window items, then the events after the seq it covers. Within a
// window a request only grows at its end, so a provider's prompt cache holds until the next
// compaction: nothing earlier is rewritten, a document change is a tool call at the end, and the
// head changes only at a window boundary.
package reqctx

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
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
	Checkpoint *event.Checkpoint
	Events     []event.Event
}

// WindowOf is the window the checkpoint event cp opens, out of events that hold every event after
// the seq it covers. Other checkpoints and events at or before that seq are left out.
func WindowOf(cp event.Event, events []event.Event) (Window, error) {
	body, err := event.Decode[event.Checkpoint](cp.Body)
	if err != nil {
		return Window{}, err
	}
	w := Window{Checkpoint: &body}
	for _, ev := range events {
		if ev.Seq > body.CoversToSeq && ev.Kind != event.KindCheckpoint {
			w.Events = append(w.Events, ev)
		}
	}
	return w, nil
}

// Resume is the window a driver resumes a session in, from its snapshot: the newest checkpoint's,
// or the first window's when the session has none.
func Resume(snap sessionlog.Snapshot) (Window, error) {
	if snap.Checkpoint == nil {
		return Window{Events: snap.Tail}, nil
	}
	return WindowOf(*snap.Checkpoint, snap.Tail)
}

// Target is the model a request is for. A reply's opaque items (thinking signatures, encrypted
// reasoning) go back only to the API kind and model that wrote them.
type Target struct {
	API   agentloop.Kind
	Model string
}

// Build is the request a model call of the window sends to target, offering tools. Its history is
// the previous request's messages, up to the newest reply, and its input what was added since.
func Build(h Head, w Window, target Target, tools []agentloop.ToolSpec) (modelcall.Request, error) {
	items, err := Items(w, target)
	if err != nil {
		return modelcall.Request{}, err
	}
	msgs, err := modelcall.Messages(items)
	if err != nil {
		return modelcall.Request{}, err
	}
	split := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == agentloop.Assistant {
			split = i
			break
		}
	}
	return modelcall.Request{System: h.System(), History: msgs[:split], Input: msgs[split:], Tools: tools}, nil
}

// noResult answers a call the log holds no result for once its reply is over, as one its turn's
// cancel stopped before it ran: every provider needs an answer for each call.
const noResult = "No result was recorded for this call: it did not run to its end."

// Items is the window as Open Responses items: the checkpoint's window items, then each event's in
// order. A failed attempt adds nothing. A reply's opaque items are kept only for target's API kind
// and model. Each call's output follows the reply that made it, before any input that arrived while
// the reply's calls ran, since a provider reads a call's answer in the message right after it.
func Items(w Window, target Target) ([]event.Item, error) {
	var out, deferred []event.Item
	if w.Checkpoint != nil {
		out = append(out, w.Checkpoint.WindowItems...)
	}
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
	for _, ev := range w.Events {
		switch ev.Kind {
		case event.KindInput:
			in, err := event.Decode[event.Input](ev.Body)
			if err != nil {
				return nil, fmt.Errorf("seq %d: %w", ev.Seq, err)
			}
			if len(pending) > 0 {
				deferred = append(deferred, in.Items...)
			} else {
				out = append(out, in.Items...)
			}
		case event.KindModelReply:
			reply, err := event.Decode[event.ModelReply](ev.Body)
			if err != nil {
				return nil, fmt.Errorf("seq %d: %w", ev.Seq, err)
			}
			if reply.Fault != nil {
				continue
			}
			settle()
			replay := reply.API == string(target.API) && reply.Model == target.Model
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
			r, err := event.Decode[event.ToolResult](ev.Body)
			if err != nil {
				return nil, fmt.Errorf("seq %d: %w", ev.Seq, err)
			}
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
