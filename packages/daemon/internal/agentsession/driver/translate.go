package driver

import (
	"encoding/json"
	"fmt"
	"iter"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// translate is a log event as the core event Step takes, or nil for one the core does not read (a
// document revision, a failed model attempt that ends no turn). A model reply or tool result is
// read from the body the session decoded once (replayEvent).
func (s *session) translate(ev replayEvent, previous event.RefusalStreak) (core.Event, error) {
	if err := ev.CheckLayout(); err != nil {
		return nil, err
	}
	switch ev.Kind {
	case event.KindInput:
		in, err := s.window.Input(ev.Event)
		if err != nil {
			return nil, err
		}
		return core.Input{Seq: ev.Seq, Wake: in.Wake}, nil
	case event.KindCancelRequested:
		return core.CancelRequested{Seq: ev.Seq}, nil
	case event.KindCloseRequested:
		return core.CloseRequested{Seq: ev.Seq}, nil
	case event.KindCompactRequested:
		req, err := event.Decode[event.CompactRequested](ev.Body)
		if err != nil {
			return nil, err
		}
		return core.ContextFull{Method: string(req.Method)}, nil
	case event.KindCompactionFailed:
		b, err := event.Decode[event.CompactionFailed](ev.Body)
		if err != nil {
			return nil, err
		}
		if b.Reason == event.ReasonNothingToCompact {
			// The core skipped it itself (CompactSkipped): it owes nothing.
			return nil, nil
		}
		// A failed repair of a refused history names the refused reply: its turn ends history_refused.
		return core.CompactFailed{HistoryRefused: b.HistoryRefusalSeq != 0}, nil
	case event.KindTurnStarted:
		b, err := event.Decode[event.TurnStarted](ev.Body)
		if err != nil {
			return nil, err
		}
		return core.TurnStarted{Seq: ev.Seq, Turn: int64(b.Turn)}, nil
	case event.KindModelReply:
		r, err := ev.modelReply()
		if err != nil {
			return nil, err
		}
		if r.Fault != nil {
			fault, ok := s.terminal[ev.Seq]
			if !ok {
				return nil, nil
			}
			return core.Reply{Seq: ev.Seq, Turn: int64(r.Turn), Step: int64(r.Step), Fault: fault, RequestSeq: r.RequestSeq}, nil
		}
		out := core.Reply{Seq: ev.Seq, Turn: int64(r.Turn), Step: int64(r.Step), RequestSeq: r.RequestSeq}
		if r.Finish == string(event.CodeOutputLimit) {
			out.Fault = core.FaultOutputLimit
			return out, nil
		}
		streak, refused := sdkRefusals(r.Items, previous)
		out.Calls = s.replyToolCalls(r.Items)
		out.Final = !refused && r.Finish != "pause_turn"
		if refused && len(out.Calls) == 0 && streak.Count >= refusalLimit {
			out.Fault = core.FaultRefusedLoop
		}
		return out, nil
	case event.KindToolPlanned:
		b, err := event.Decode[event.ToolPlanned](ev.Body)
		if err != nil {
			return nil, err
		}
		return core.ToolPlanned{Seq: ev.Seq, Call: core.CallID(b.CallID), EndsTurn: b.EndsTurn}, nil
	case event.KindToolStarted:
		b, err := event.Decode[event.ToolStarted](ev.Body)
		if err != nil {
			return nil, err
		}
		return core.ToolStarted{Seq: ev.Seq, Call: core.CallID(b.CallID)}, nil
	case event.KindToolResult:
		b, err := ev.toolResult()
		if err != nil {
			return nil, err
		}
		status, err := resultStatus(b.Status)
		if err != nil {
			return nil, err
		}
		return core.ToolResult{Seq: ev.Seq, Call: core.CallID(b.CallID), Status: status}, nil
	case event.KindCancelApplied:
		b, err := event.Decode[event.CancelApplied](ev.Body)
		if err != nil {
			return nil, err
		}
		code := core.CodeCancelled
		if b.Code != "" {
			if code, err = coreCode(b.Code); err != nil {
				return nil, err
			}
		}
		return core.CancelApplied{Seq: ev.Seq, Turn: int64(b.Turn), Code: code}, nil
	case event.KindTurnEnded:
		b, err := event.Decode[event.TurnEnded](ev.Body)
		if err != nil {
			return nil, err
		}
		code, err := coreCode(b.Code)
		if err != nil {
			return nil, err
		}
		return core.TurnEnded{Seq: ev.Seq, Turn: int64(b.Turn), Code: code}, nil
	case event.KindCheckpoint:
		b, err := event.Decode[event.Checkpoint](ev.Body)
		if err != nil {
			return nil, err
		}
		return core.Checkpoint{Seq: ev.Seq, CoversTo: b.CoversToSeq}, nil
	case event.KindSessionEnded:
		b, err := event.Decode[event.SessionEnded](ev.Body)
		if err != nil {
			return nil, err
		}
		code, err := coreCode(b.Code)
		if err != nil {
			return nil, err
		}
		return core.SessionEnded{Seq: ev.Seq, Code: code}, nil
	case event.KindChildEndPublished:
		return core.ChildEndPublished{Seq: ev.Seq}, nil
	}
	return nil, nil
}

// replyToolCalls is the calls of a reply the driver plans: each function call the reply does not
// answer itself, placed where its tool_planned placed it, or, before it is planned, where
// tools.Plan places it, as PlanTool will record it.
func (s *session) replyToolCalls(items []event.Item) []core.ToolCall {
	var calls []core.ToolCall
	for item := range unansweredCalls(items) {
		id := core.CallID(item.CallID)
		planned, ok := s.planned[id]
		if !ok {
			planned, _ = s.d.tools.Plan(item.CallID, item.Name, json.RawMessage(item.Arguments), s.base)
		}
		s.replyCalls[id] = item
		calls = append(calls, core.ToolCall{ID: id, Placement: corePlacement(planned.Placement)})
	}
	return calls
}

func unansweredCalls(items []event.Item) iter.Seq[event.Item] {
	return func(yield func(event.Item) bool) {
		var answered map[string]bool
		for _, item := range items {
			if item.Type == event.ItemFunctionCallOutput {
				if answered == nil {
					answered = make(map[string]bool)
				}
				answered[item.CallID] = true
			}
		}
		for _, item := range items {
			if item.Type == event.ItemFunctionCall && item.CallID != "" && !answered[item.CallID] && !yield(item) {
				return
			}
		}
	}
}

// terminalReplies finds failed model attempts that themselves ended a turn. A later
// attempt or cancel_applied supersedes the failure; replay must let that event act instead.
func terminalReplies(tail []event.Event) map[int64]core.Fault {
	out := map[int64]core.Fault{}
	for i, ev := range tail {
		if ev.Kind != event.KindModelReply {
			continue
		}
		r, err := event.Decode[event.ModelReply](ev.Body)
		if err != nil || r.Fault == nil {
			continue
		}
		if r.Fault.HistoryRefusal == event.HistoryRefusedPlain {
			out[ev.Seq] = core.FaultHistoryRefused
		}
	later:
		for _, next := range tail[i+1:] {
			switch next.Kind {
			case event.KindModelReply:
				n, err := event.Decode[event.ModelReply](next.Body)
				if err == nil && n.Turn == r.Turn && n.Step == r.Step {
					delete(out, ev.Seq)
					break later
				}
			case event.KindCancelApplied:
				n, err := event.Decode[event.CancelApplied](next.Body)
				if err == nil && n.Turn == r.Turn {
					delete(out, ev.Seq)
					break later
				}
			case event.KindTurnEnded:
				n, err := event.Decode[event.TurnEnded](next.Body)
				if err == nil && n.Turn == r.Turn {
					out[ev.Seq] = faultOf(n.Code)
					break later
				}
			}
		}
	}
	return out
}

// callIDChars is what the executor takes in a call id (executor.validCall), and Anthropic in a
// tool_use id.
var callIDChars = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// maxWireCallID is shared across routes so switching providers never changes the association.
const maxWireCallID = 64

// sessionCallIDs gives distinct calls session-wide ids, but an exact repetition by the
// provider is one call, not another execution. Inline SDK results follow all the calls.
func sessionCallIDs(blocks []agentloop.Block, turn, step int64) []agentloop.Block {
	first := 0
	for first < len(blocks) && blocks[first].Kind != agentloop.ToolCallBlock && blocks[first].Kind != agentloop.ToolResultBlock {
		first++
	}
	if first == len(blocks) {
		return blocks
	}
	prefix := fmt.Sprintf("t%ds%d_", turn, step)
	out := make([]agentloop.Block, first, len(blocks))
	copy(out, blocks)
	type namedID struct{ id, name string }
	type callKey struct {
		namedID
		args string
	}
	seen := map[callKey]bool{}
	firstID := map[string]string{}
	named := map[namedID]string{}
	used := map[string]bool{}
	for _, b := range blocks[first:] {
		switch b.Kind {
		case agentloop.ToolResultBlock:
			continue
		case agentloop.ToolCallBlock:
			key := namedID{b.ToolCallID, b.Name}
			exact := callKey{key, string(b.Input)}
			if seen[exact] {
				continue
			}
			seen[exact] = true
			own := callIDChars.ReplaceAllString(b.ToolCallID, "_")
			id := prefix + own[:min(len(own), maxWireCallID-len(prefix))]
			for n := 2; used[id]; n++ {
				suffix := "_" + strconv.Itoa(n)
				id = prefix + own[:min(len(own), maxWireCallID-len(prefix)-len(suffix))] + suffix
			}
			used[id] = true
			if firstID[key.id] == "" {
				firstID[key.id] = id
			}
			if named[key] == "" {
				named[key] = id
			}
			b.ToolCallID = id
		}
		out = append(out, b)
	}
	for _, b := range blocks[first:] {
		if b.Kind != agentloop.ToolResultBlock {
			continue
		}
		id := named[namedID{b.ToolCallID, b.Name}]
		if id == "" && b.Name == "" {
			id = firstID[b.ToolCallID]
		}
		if used[id] {
			delete(used, id)
			b.ToolCallID = id
			out = append(out, b)
		}
	}
	return out
}

func corePlacement(p event.Placement) core.Placement {
	if p == event.PlacementDriver {
		return core.PlaceDriver
	}
	return core.PlaceExecutor
}

// resultStatus is the core's status for a tool_result's; a status the driver does not know is an
// error, not an ok result.
func resultStatus(s event.ResultStatus) (core.ResultStatus, error) {
	switch s {
	case event.StatusOK:
		return core.ResultOK, nil
	case event.StatusError:
		return core.ResultError, nil
	case event.StatusCancelled:
		return core.ResultCancelled, nil
	case event.StatusTimeout:
		return core.ResultTimeout, nil
	case event.StatusMayHaveRun:
		return core.ResultMayHaveRun, nil
	case event.StatusNotStarted:
		return core.ResultNotStarted, nil
	}
	return 0, fmt.Errorf("no tool result status %q", s)
}

var turnCodes = []struct {
	log  event.TurnCode
	core core.TurnCode
}{
	{event.CodeDone, core.CodeDone},
	{event.CodeCancelled, core.CodeCancelled},
	{event.CodeCostLimit, core.CodeCostLimit},
	{event.CodeContextOverflow, core.CodeContextOverflow},
	{event.CodeModelRefused, core.CodeModelRefused},
	{event.CodeProviderError, core.CodeProviderError},
	{event.CodeRefusedLoop, core.CodeRefusedLoop},
	{event.CodeClosed, core.CodeClosed},
	{event.CodeOutputLimit, core.CodeOutputLimit},
	{event.CodeStepLimit, core.CodeStepLimit},
	{event.CodeHistoryRefused, core.CodeHistoryRefused},
}

func coreCode(c event.TurnCode) (core.TurnCode, error) {
	for _, tc := range turnCodes {
		if tc.log == c {
			return tc.core, nil
		}
	}
	return 0, fmt.Errorf("no turn code %q", c)
}

func logCode(c core.TurnCode) event.TurnCode {
	for _, tc := range turnCodes {
		if tc.core == c {
			return tc.log
		}
	}
	return event.CodeProviderError
}

// faultOf is the core's fault for the code a failed model call ends its turn with.
func faultOf(c event.TurnCode) core.Fault {
	switch c {
	case event.CodeCostLimit:
		return core.FaultCostLimit
	case event.CodeContextOverflow:
		return core.FaultContextOverflow
	case event.CodeModelRefused:
		return core.FaultModelRefused
	case event.CodeRefusedLoop:
		return core.FaultRefusedLoop
	case event.CodeStepLimit:
		return core.FaultStepLimit
	case event.CodeHistoryRefused:
		return core.FaultHistoryRefused
	}
	return core.FaultProviderError
}

// text is the prose of items' assistant messages.
func text(items []event.Item) string {
	var b strings.Builder
	for _, item := range items {
		if item.Type != event.ItemMessage || item.Role != event.RoleAssistant {
			continue
		}
		for _, p := range item.Content {
			b.WriteString(p.Text + p.Refusal)
		}
	}
	return b.String()
}
