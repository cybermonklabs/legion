// Package reqctx builds each model request of a session from its log, and the window items the
// compaction methods soft and shake open the next context window with.
//
// A request is the window's head (the role prompt, the rules and the skills index as one system
// prompt, and the tools), recorded in the checkpoint that opened the window, then that
// checkpoint's window items, then the events after the seq it covers. Within a window a request
// only grows at its end, so a provider's prompt cache holds until the next compaction: nothing
// earlier is rewritten, a document change is a tool call at the end, and the head is built again
// only when a new checkpoint opens a window.
package reqctx

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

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
// first window), the seq of that checkpoint's event (0 for none), and the events after the seq it
// covers, in order. A model reply whose request_seq is below OpenedAt answered a request an earlier
// window built.
type Window struct {
	Checkpoint *event.Checkpoint
	OpenedAt   int64
	Events     []event.Event
	// A window built as a literal has events without decoded bodies; match a body by sequence before using it.
	bodies []body
	// held is the encoded size of the events bodies holds (Bytes).
	held            int
	projections     map[Target]*projection
	workspaceNotice bool
	refusals        map[Target]rejection
	refusalsRead    int
	failedRepair    int64
}

type body struct {
	seq int64
	// size is the event body's length as the log encodes it.
	size   int
	input  *event.Input
	reply  *event.ModelReply
	result *event.ToolResult
	err    error
}

var decodes atomic.Int64

// DecodeCount returns the process-wide count of request-window body decodes for regression tests.
func DecodeCount() int64 { return decodes.Load() }

func decodeBody(ev event.Event) body {
	b := body{seq: ev.Seq, size: len(ev.Body)}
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
	case event.KindWorkspaceSet:
		set, err := event.Decode[event.WorkspaceSet](ev.Body)
		if err != nil {
			b.err = err
			break
		}
		item := event.Text(event.RoleUser, event.HarnessNotice("The workspace was detached. Workspace tools cannot run."))
		item.ID = event.WorkspaceDetachedItem
		if set.Workspace != nil {
			item = event.Text(event.RoleUser, event.HarnessNotice("A workspace is attached. Workspace tools can run."))
			item.ID = event.WorkspaceAttachedItem
		}
		b.input = &event.Input{Items: []event.Item{item}}
	}
	return b
}

// Append holds input text, a model reply and a tool result only in its decoded body. The durable
// event keeps its original encoding in the log.
func (w *Window) Append(ev event.Event) {
	for i := len(w.bodies); i < len(w.Events); i++ {
		w.workspaceNotice = w.workspaceNotice || w.Events[i].Kind == event.KindWorkspaceSet
		w.addBody(decodeBody(w.Events[i]))
	}
	for _, dropped := range w.bodies[len(w.Events):] {
		w.held -= dropped.size
	}
	w.bodies = w.bodies[:len(w.Events)]
	b := decodeBody(ev)
	w.addBody(b)
	w.Events = append(w.Events, windowEvent(ev, b))
	w.workspaceNotice = w.workspaceNotice || ev.Kind == event.KindWorkspaceSet
}

func (w *Window) addBody(b body) {
	w.bodies = append(w.bodies, b)
	w.held += b.size
}

func windowEvent(ev event.Event, decoded body) event.Event {
	switch ev.Kind {
	case event.KindInput, event.KindModelReply, event.KindToolResult:
		if decoded.err == nil {
			ev.Body = nil
		}
	}
	return ev
}

// Bytes is the size of the window's events as the log encodes them: what the window holds
// decoded, and what each request carries of it, grow with it, images at their encoded size.
func (w Window) Bytes() int {
	n := w.held
	for _, ev := range w.Events[min(len(w.bodies), len(w.Events)):] {
		n += len(ev.Body)
	}
	return n
}

func (w Window) body(i int) body {
	ev := w.Events[i]
	if i < len(w.bodies) && w.bodies[i].seq == ev.Seq {
		return w.bodies[i]
	}
	return decodeBody(ev)
}

// Input returns the decoded input for ev. Its Items must not be changed.
// The same event may be used by the window fold, core translation, and sizing.
func (w Window) Input(ev event.Event) (event.Input, error) {
	if b, ok := w.decoded(ev); ok && ev.Kind == event.KindInput {
		return *b.input, b.err
	}
	return event.Decode[event.Input](ev.Body)
}

// Reply returns the decoded model reply for ev, as Input does an input's.
func (w Window) Reply(ev event.Event) (event.ModelReply, error) {
	if b, ok := w.decoded(ev); ok && ev.Kind == event.KindModelReply {
		return *b.reply, b.err
	}
	return event.Decode[event.ModelReply](ev.Body)
}

// Result returns the decoded tool result for ev, as Input does an input's.
func (w Window) Result(ev event.Event) (event.ToolResult, error) {
	if b, ok := w.decoded(ev); ok && ev.Kind == event.KindToolResult {
		return *b.result, b.err
	}
	return event.Decode[event.ToolResult](ev.Body)
}

// decoded is the window's body for the event of ev's seq and kind, if it holds one.
func (w Window) decoded(ev event.Event) (body, bool) {
	events := w.Events
	i := len(events) - 1
	if i >= 0 && events[i].Seq != ev.Seq {
		i, _ = slices.BinarySearchFunc(events, ev.Seq, func(e event.Event, seq int64) int {
			return cmp.Compare(e.Seq, seq)
		})
	}
	if i >= 0 && i < len(events) && events[i].Seq == ev.Seq && events[i].Kind == ev.Kind {
		return w.body(i), true
	}
	return body{}, false
}

// WindowOf is the window the checkpoint event cp opens, out of events that hold every event after
// the seq it covers. Other checkpoints and events at or before that seq are left out.
func WindowOf(cp event.Event, events []event.Event) (Window, error) {
	return (Window{Events: events}).atCheckpoint(cp)
}

func (w Window) atCheckpoint(cp event.Event) (Window, error) {
	body, err := event.Decode[event.Checkpoint](cp.Body)
	if err != nil {
		return Window{}, err
	}
	next := Window{Checkpoint: &body, OpenedAt: cp.Seq}
	for i, ev := range w.Events {
		if ev.Seq > body.CoversToSeq && ev.Kind != event.KindCheckpoint {
			b := w.body(i)
			next.Events = append(next.Events, windowEvent(ev, b))
			next.addBody(b)
			next.workspaceNotice = next.workspaceNotice || ev.Kind == event.KindWorkspaceSet
		}
	}
	return next, nil
}

// Rebase replaces the live window at every committed checkpoint. Cached messages and provider
// encodings never cross the boundary, even if the checkpoint keeps some of the old tail.
func (w *Window) Rebase(checkpoint event.Event) error {
	next, err := w.atCheckpoint(checkpoint)
	if err != nil {
		return err
	}
	*w = next
	return nil
}

// ForCompaction releases encoded request prefixes before building the summary's
// separate request. The original events still rebuild the same prompt if the
// compaction fails.
func (w *Window) ForCompaction() Window {
	w.projections = nil
	return *w
}

// Resume is the window a driver resumes a session in, from what a load of its log read: the newest
// checkpoint (nil for none) and the events after the seq it covers. With no checkpoint, it is the
// first window.
func Resume(checkpoint *event.Event, tail []event.Event) (Window, error) {
	if checkpoint == nil {
		w := Window{Events: make([]event.Event, len(tail)), bodies: make([]body, 0, len(tail))}
		for i, ev := range tail {
			w.addBody(decodeBody(ev))
			w.Events[i] = windowEvent(ev, w.bodies[i])
			w.workspaceNotice = w.workspaceNotice || ev.Kind == event.KindWorkspaceSet
		}
		return w, nil
	}
	return WindowOf(*checkpoint, tail)
}

// Target is the destination of a request. ReplayScope binds opaque items to the
// Responses credential scope; Anthropic thinking stays within its API family and prompt.
type Target struct {
	API           agentloop.Kind
	Model         string
	ReplayScope   string
	openedAt      int64
	headDigest    string
	opaqueThrough int64
}

// RouteTarget is the request destination of a resolved model route.
func RouteTarget(route modelcall.Route) Target {
	return Target{API: route.Model.Endpoint.Kind, Model: route.Model.ID, ReplayScope: route.ReplayScope()}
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
	rejected := w.rejectionFor(target)
	target = rejected.target(target, head.Digest, w.OpenedAt)
	items, err := projectItems(w, target)
	if err != nil {
		return modelcall.Request{}, err
	}
	msgs, err := modelcall.Messages(items)
	if err != nil {
		return modelcall.Request{}, err
	}
	req := request(head, msgs, lastAssistant(msgs, 0, 0))
	req.RefusedHistory = rejected.plain.Seq != 0
	return req, nil
}

func lastAssistant(msgs []agentloop.Message, start, otherwise int) int {
	for i := len(msgs) - 1; i >= start; i-- {
		if msgs[i].Role == agentloop.Assistant {
			return i
		}
	}
	return otherwise
}

func request(head event.WindowHead, msgs []agentloop.Message, split int) modelcall.Request {
	tools := make([]agentloop.ToolSpec, len(head.Tools))
	for i, t := range head.Tools {
		tools[i] = agentloop.ToolSpec{Name: t.Name, Description: t.Description, Schema: t.Schema}
	}
	return modelcall.Request{System: head.SystemPrompt, HeadDigest: head.Digest, History: msgs[:split:split], Input: msgs[split:len(msgs):len(msgs)], Tools: tools}
}

// WorkspaceChanges renders provider-native tool changes without editing the window's tools
// array. Anchor each change after the last message of a user/tool group, which is where
// Anthropic permits changes. The workspace event also has prose for routes with no native change.
func (w Window) WorkspaceChanges(head event.WindowHead, req modelcall.Request) []agentloop.ToolChange {
	if len(head.WorkspaceTools) == 0 || head.WorkspaceAtOpen && !w.workspaceNotice {
		return nil
	}
	var changes []agentloop.ToolChange
	var all, local []string
	available, sent := head.WorkspaceAtOpen, true
	last := -1
	flush := func() {
		if last < 0 || sent == available {
			return
		}
		if all == nil {
			all = make([]string, 0, len(req.Tools))
			local = make([]string, 0, len(req.Tools)-len(head.WorkspaceTools))
			for _, tool := range req.Tools {
				all = append(all, tool.Name)
				if !slices.Contains(head.WorkspaceTools, tool.Name) {
					local = append(local, tool.Name)
				}
			}
		}
		allowed := local
		if available {
			allowed = all
		}
		changes = append(changes, agentloop.ToolChange{After: last, Allowed: allowed})
		sent = available
	}
	index := 0
	for _, messages := range [2][]agentloop.Message{req.History, req.Input} {
		for _, msg := range messages {
			if msg.Role == agentloop.Assistant {
				flush()
				last = -1
			} else if len(msg.Blocks) > 0 {
				last = index
				switch msg.Blocks[0].ItemID {
				case event.WorkspaceAttachedItem:
					available = true
				case event.WorkspaceDetachedItem:
					available = false
				}
			}
			index++
		}
	}
	flush()
	return changes
}

// noResult answers a call the log holds no result for once its reply is over, as one its turn's
// cancel stopped before it ran: every provider needs an answer for each call.
const noResult = "No result was recorded for this call: it did not run to its end."

// Items is the window as Open Responses items: the checkpoint's window items, then each event's in
// order. A failed attempt supplies no reply. Opaque items from the same prompt head may pass
// the destination's replay rules. An input committed above request_seq
// follows that reply, which never saw it. Each call's output follows the reply that made it, before
// any input that arrived while the reply's calls ran, since a provider reads a call's answer in the
// message right after it.
func Items(w Window, target Target) ([]event.Item, error) {
	digest := ""
	if w.Checkpoint != nil && w.Checkpoint.WindowHead != nil {
		digest = w.Checkpoint.WindowHead.Digest
	}
	target = w.rejectionFor(target).target(target, digest, w.OpenedAt)
	return projectItems(w, target)
}

func projectItems(w Window, target Target) ([]event.Item, error) {
	var f itemFold
	if w.Checkpoint != nil {
		f.checkpoint(w.Checkpoint.WindowItems)
	}
	order, err := placeInputs(w)
	if err != nil {
		return nil, err
	}
	for _, i := range order {
		if err := f.event(w.Events[i], w.body(i), target); err != nil {
			return nil, err
		}
	}
	f.settle()
	return f.out, nil
}

type itemFold struct {
	out, deferred []event.Item
	pending       []pendingCall
	seenCalls     map[string]bool
	seenReasoning map[string]bool
}

type pendingCall struct{ logID, requestID string }

func (f *itemFold) call(item event.Item) event.Item {
	if f.seenCalls == nil {
		f.seenCalls = make(map[string]bool)
	}
	id := item.CallID
	for n := len(f.seenCalls); f.seenCalls[item.CallID]; n++ {
		item.CallID = "r" + strconv.Itoa(n) + "_" + id
	}
	f.seenCalls[item.CallID] = true
	f.pending = append(f.pending, pendingCall{id, item.CallID})
	return item
}

func (f *itemFold) answer(callID string) (string, bool) {
	for i, call := range f.pending {
		if call.logID == callID {
			f.pending = append(f.pending[:i], f.pending[i+1:]...)
			return call.requestID, true
		}
	}
	return "", false
}

func (f *itemFold) settle() {
	for _, call := range f.pending {
		f.out = append(f.out, modelcall.ResultItem(call.requestID, event.StatusError, event.TextResult(noResult, true)))
	}
	f.pending = f.pending[:0]
	f.out = append(f.out, f.deferred...)
	clear(f.deferred)
	f.deferred = f.deferred[:0]
}

func (f *itemFold) event(ev event.Event, b body, target Target) error {
	if b.err != nil {
		return fmt.Errorf("seq %d: %w", ev.Seq, b.err)
	}
	switch ev.Kind {
	case event.KindInput, event.KindWorkspaceSet:
		if len(f.pending) > 0 {
			f.deferred = append(f.deferred, b.input.Items...)
		} else {
			f.out = append(f.out, b.input.Items...)
		}
	case event.KindModelReply:
		reply := b.reply
		if reply.Fault != nil {
			return nil
		}
		f.settle()
		replay := ev.Seq > target.opaqueThrough && reply.RequestSeq >= target.openedAt &&
			target.headDigest != "" && reply.ReplayHead == target.headDigest
		// Anthropic Messages drops thinking it cannot read on a model/account switch;
		// it binds preserved thinking to the conversation prefix. Responses requires
		// the originating API, model and credential scope as well.
		// https://platform.claude.com/docs/en/build-with-claude/preserved-thinking
		replayThinking := replay && anthropicFamily(target.API) && anthropicFamily(agentloop.Kind(reply.API))
		replayReasoning := replay && target.API == agentloop.OpenAIResponses && reply.API == string(target.API) &&
			reply.Model == target.Model && target.ReplayScope != "" && reply.ReplayScope == target.ReplayScope
		// A Responses reasoning item must precede its associated output. A cut or
		// thinking-only reply cannot supply that output.
		follows := lastReplyOutput(reply.Items)
		var inline []event.Item
		for i, item := range reply.Items {
			switch item.Type {
			case event.ItemReasoning:
				if !replayReasoning || i >= follows ||
					item.ID == "" || item.EncryptedContent == "" || f.seenReasoning[item.ID] {
					continue
				}
				if f.seenReasoning == nil {
					f.seenReasoning = make(map[string]bool)
				}
				f.seenReasoning[item.ID] = true
			case modelcall.ItemAnthropicThinking, modelcall.ItemAnthropicRedactedThinking:
				if !replayThinking || i >= follows || item.EncryptedContent == "" {
					continue
				}
			case event.ItemFunctionCall:
				item = f.call(item)
			case event.ItemFunctionCallOutput:
				inline = append(inline, item)
				continue
			}
			f.out = append(f.out, item)
		}
		for _, item := range inline {
			if id, ok := f.answer(item.CallID); ok {
				item.CallID = id
				f.out = append(f.out, item)
			}
		}
	case event.KindToolResult:
		r := b.result
		id, ok := f.answer(r.CallID)
		if !ok {
			return nil
		}
		item := modelcall.ResultItem(id, r.Status, r.Result)
		item.ID = resultID(ev.Seq)
		f.out = append(f.out, item)
		if len(f.pending) == 0 {
			f.settle()
		}
	}
	return nil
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
		if (ev.Kind == event.KindInput || ev.Kind == event.KindWorkspaceSet) && nextRequestSeq[i] > 0 && ev.Seq > nextRequestSeq[i] {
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
