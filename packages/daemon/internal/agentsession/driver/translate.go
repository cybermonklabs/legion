package driver

import (
	"encoding/json"
	"fmt"
	"iter"
	"regexp"
	"strconv"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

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
	case event.KindStopRequested:
		b, err := event.Decode[event.StopRequested](ev.Body)
		if err != nil {
			return nil, err
		}
		var origins []string
		if b.Origins != nil {
			origins = make([]string, len(b.Origins))
		}
		for i, origin := range b.Origins {
			origins[i] = origin.String()
		}
		return core.StopRequested{Seq: ev.Seq, Origins: origins}, nil
	case event.KindStopChildren:
		b, err := event.Decode[event.StopChildren](ev.Body)
		if err != nil {
			return nil, err
		}
		var children []core.ChildAsk
		if b.Children != nil {
			children = make([]core.ChildAsk, len(b.Children))
		}
		for i, child := range b.Children {
			children[i] = core.ChildAsk{Child: child.Child.String(), Request: child.ChildRequestSeq}
		}
		return core.ChildrenStopping{Seq: ev.Seq, Request: b.RequestSeq, Children: children}, nil
	case event.KindChildStopped:
		b, err := event.Decode[event.ChildStopped](ev.Body)
		if err != nil {
			return nil, err
		}
		return core.ChildStopped{Seq: ev.Seq, Child: b.Child.String(), Request: b.ChildRequestSeq}, nil
	case event.KindStopComplete:
		b, err := event.Decode[event.StopComplete](ev.Body)
		if err != nil {
			return nil, err
		}
		return core.StopComplete{Seq: ev.Seq, Request: b.RequestSeq}, nil
	case event.KindHoldSet:
		b, err := event.Decode[event.HoldSet](ev.Body)
		if err != nil {
			return nil, err
		}
		var origins []string
		if b.Origins != nil {
			origins = make([]string, len(b.Origins))
		}
		for i, origin := range b.Origins {
			origins[i] = origin.String()
		}
		return core.HoldSet{Seq: ev.Seq, Origins: origins}, nil
	case event.KindHoldReleased:
		b, err := event.Decode[event.HoldReleased](ev.Body)
		if err != nil {
			return nil, err
		}
		return core.HoldReleased{Seq: ev.Seq, Origin: b.Origin.String()}, nil
	case event.KindLaunchReserved:
		b, err := event.Decode[event.LaunchReserved](ev.Body)
		if err != nil {
			return nil, err
		}
		return core.LaunchReserved{Seq: ev.Seq, Incarnation: coreIncarnation(b.Incarnation)}, nil
	case event.KindProcessesEnded:
		b, err := event.Decode[event.ProcessesEnded](ev.Body)
		if err != nil {
			return nil, err
		}
		if b.DrainID != nil {
			return nil, nil
		}
		scope := core.ScopeGeneration
		if b.Scope == "session_cgroup" {
			scope = core.ScopeSessionCgroup
		} else if b.Scope != "" {
			return nil, fmt.Errorf("unknown evidence scope %q", b.Scope)
		}
		return core.ProcessesEnded{Seq: ev.Seq, Incarnation: coreIncarnation(b.Incarnation), Generation: b.Generation, Cutoff: b.Cutoff, Scope: scope}, nil
	case event.KindEvidenceSettled:
		b, err := event.Decode[event.EvidenceSettled](ev.Body)
		if err != nil {
			return nil, err
		}
		if !b.Basis.Valid() {
			return nil, fmt.Errorf("unknown evidence basis %q", b.Basis)
		}
		scope := core.ScopeGeneration
		if b.Basis == event.BasisSessionCgroup {
			scope = core.ScopeSessionCgroup
		}
		return core.ProcessesEnded{Seq: ev.Seq, Incarnation: coreIncarnation(b.Incarnation), Cutoff: b.CoveredThrough, Scope: scope}, nil
	case event.KindProcessesLost:
		b, err := event.Decode[event.ProcessesLost](ev.Body)
		if err != nil {
			return nil, err
		}
		return core.ProcessesLost{Seq: ev.Seq, Incarnation: coreIncarnation(b.Incarnation)}, nil
	case event.KindCallsFenced:
		b, err := event.Decode[event.CallsFenced](ev.Body)
		if err != nil {
			return nil, err
		}
		return core.CallsFenced{Seq: ev.Seq, Incarnation: coreIncarnation(b.Incarnation)}, nil
	case event.KindEvidenceAsked:
		b, err := event.Decode[event.EvidenceAsked](ev.Body)
		if err != nil {
			return nil, err
		}
		var unresolved []core.Incarnation
		if b.Unresolved != nil {
			unresolved = make([]core.Incarnation, len(b.Unresolved))
		}
		for i, incarnation := range b.Unresolved {
			unresolved[i] = coreIncarnation(incarnation)
		}
		return core.EvidenceAsked{Seq: ev.Seq, Request: b.RequestSeq, Unresolved: unresolved}, nil
	case event.KindMigrated:
		return nil, nil
	case event.KindCompactRequested:
		_, err := event.Decode[event.CompactRequested](ev.Body)
		return nil, err
	case event.KindCompactionFailed:
		b, err := event.Decode[event.CompactionFailed](ev.Body)
		if err != nil {
			return nil, err
		}
		if b.RequestSeq != 0 || b.Reason == event.ReasonNothingToCompact {
			return nil, nil
		}
		if b.Reason == event.ReasonStopping {
			return core.CompactFailed{Stopping: true}, nil
		}
		if b.Reason == event.ReasonInterrupted {
			return core.CompactFailed{Interrupted: true}, nil
		}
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
		return core.ToolStarted{Seq: ev.Seq, Call: core.CallID(b.CallID), Incarnation: core.Incarnation{Executor: b.ExecutorID, ID: b.ExecutorIncarnation}}, nil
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
	}
	return nil, nil
}

func coreIncarnation(i event.Incarnation) core.Incarnation {
	return core.Incarnation{Executor: i.ExecutorID, ID: i.Incarnation.String()}
}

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

var callIDChars = regexp.MustCompile(`[^A-Za-z0-9_-]`)

const maxWireCallID = 64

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
