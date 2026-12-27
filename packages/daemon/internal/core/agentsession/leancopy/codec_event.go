package leancopy

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leancodec"
)

const (
	tagOpened = iota
	tagInput
	tagTurnStarted
	tagReply
	tagToolPlanned
	tagToolStarted
	tagToolResult
	tagCancelRequested
	tagCancelApplied
	tagTurnEnded
	tagCheckpoint
	_
	_
	tagLeaseLost
	tagRecovered
	tagContextFull
	tagCompactFailed
	_
	tagLimitReached
	tagStopRequested
	tagChildrenStopping
	tagChildStopped
	tagStopComplete
	tagHoldSet
	tagHoldReleased
	tagProcessesEnded
	tagProcessesLost
	tagCallsFenced
	tagEvidenceAsked
	tagCompleteRefused
	tagRetryStops
	tagLaunchReserved
)

func PutEvent(w *leancodec.Writer, e agentsession.Event) {
	switch e := e.(type) {
	case agentsession.Opened:
		w.Int64(tagOpened)
		w.String(e.Parent)
	case agentsession.Input:
		w.Int64(tagInput)
		w.Int64(e.Seq)
		w.Bool(e.Wake)
	case agentsession.TurnStarted:
		w.Int64(tagTurnStarted)
		w.Int64(e.Seq)
		w.Int64(e.Turn)
	case agentsession.Reply:
		w.Int64(tagReply)
		w.Int64(e.Seq)
		w.Int64(e.Turn)
		w.Int64(e.Step)
		w.Int64(e.RequestSeq)
		leancodec.List(w, e.Calls, PutToolCall)
		w.Bool(e.Final)
		w.Int64(int64(e.Fault))
	case agentsession.ToolPlanned:
		w.Int64(tagToolPlanned)
		w.Int64(e.Seq)
		w.String(string(e.Call))
		w.Bool(e.EndsTurn)
	case agentsession.ToolStarted:
		w.Int64(tagToolStarted)
		w.Int64(e.Seq)
		w.String(string(e.Call))
		putIncarnation(w, e.Incarnation)
	case agentsession.ToolResult:
		w.Int64(tagToolResult)
		w.Int64(e.Seq)
		w.String(string(e.Call))
		w.Int64(int64(e.Status))
	case agentsession.CancelRequested:
		w.Int64(tagCancelRequested)
		w.Int64(e.Seq)
	case agentsession.CancelApplied:
		w.Int64(tagCancelApplied)
		w.Int64(e.Seq)
		w.Int64(e.Turn)
		w.Int64(int64(e.Code))
	case agentsession.TurnEnded:
		w.Int64(tagTurnEnded)
		w.Int64(e.Seq)
		w.Int64(e.Turn)
		w.Int64(int64(e.Code))
	case agentsession.Checkpoint:
		w.Int64(tagCheckpoint)
		w.Int64(e.Seq)
		w.Int64(e.CoversTo)
	case agentsession.LeaseLost:
		w.Int64(tagLeaseLost)
	case agentsession.Recovered:
		w.Int64(tagRecovered)
		leancodec.List(w, e.Live, putID)
		leancodec.List(w, e.Exited, putID)
		leancodec.List(w, e.Missing, putID)
	case agentsession.ContextFull:
		w.Int64(tagContextFull)
		w.String(e.Method)
	case agentsession.CompactFailed:
		w.Int64(tagCompactFailed)
		w.Bool(e.HistoryRefused)
		w.Bool(e.Stopping)
		w.Bool(e.Interrupted)
	case agentsession.LimitReached:
		w.Int64(tagLimitReached)
		w.Int64(e.Turn)
	case agentsession.StopRequested:
		w.Int64(tagStopRequested)
		w.Int64(e.Seq)
		leancodec.List(w, e.Origins, putString)
	case agentsession.ChildrenStopping:
		w.Int64(tagChildrenStopping)
		w.Int64(e.Seq)
		w.Int64(e.Request)
		leancodec.List(w, e.Children, putChildAsk)
	case agentsession.ChildStopped:
		w.Int64(tagChildStopped)
		w.Int64(e.Seq)
		w.String(e.Child)
		w.Int64(e.Request)
	case agentsession.StopComplete:
		w.Int64(tagStopComplete)
		w.Int64(e.Seq)
		w.Int64(e.Request)
	case agentsession.HoldSet:
		w.Int64(tagHoldSet)
		w.Int64(e.Seq)
		leancodec.List(w, e.Origins, putString)
	case agentsession.HoldReleased:
		w.Int64(tagHoldReleased)
		w.Int64(e.Seq)
		w.String(e.Origin)
	case agentsession.ProcessesEnded:
		w.Int64(tagProcessesEnded)
		w.Int64(e.Seq)
		putIncarnation(w, e.Incarnation)
		w.Int64(e.Generation)
		w.Int64(e.Cutoff)
		w.Int64(int64(e.Scope))
	case agentsession.ProcessesLost:
		w.Int64(tagProcessesLost)
		w.Int64(e.Seq)
		putIncarnation(w, e.Incarnation)
	case agentsession.CallsFenced:
		w.Int64(tagCallsFenced)
		w.Int64(e.Seq)
		putIncarnation(w, e.Incarnation)
	case agentsession.EvidenceAsked:
		w.Int64(tagEvidenceAsked)
		w.Int64(e.Seq)
		w.Int64(e.Request)
		leancodec.List(w, e.Unresolved, putIncarnation)
	case agentsession.CompleteRefused:
		w.Int64(tagCompleteRefused)
		w.Int64(e.Request)
	case agentsession.RetryStops:
		w.Int64(tagRetryStops)
	case agentsession.LaunchReserved:
		w.Int64(tagLaunchReserved)
		w.Int64(e.Seq)
		putIncarnation(w, e.Incarnation)
	default:
		panic(fmt.Sprintf("leancopy: no encoding of the event %T", e))
	}
}

func GetEvent(r *leancodec.Reader) agentsession.Event {
	switch r.Int64() {
	case tagOpened:
		return agentsession.Opened{Parent: r.String()}
	case tagInput:
		return agentsession.Input{Seq: r.Int64(), Wake: r.Bool()}
	case tagTurnStarted:
		return agentsession.TurnStarted{Seq: r.Int64(), Turn: r.Int64()}
	case tagReply:
		return agentsession.Reply{Seq: r.Int64(), Turn: r.Int64(), Step: r.Int64(), RequestSeq: r.Int64(),
			Calls: leancodec.ReadList(r, GetToolCall), Final: r.Bool(), Fault: agentsession.Fault(r.Int64())}
	case tagToolPlanned:
		return agentsession.ToolPlanned{Seq: r.Int64(), Call: getID(r), EndsTurn: r.Bool()}
	case tagToolStarted:
		return agentsession.ToolStarted{Seq: r.Int64(), Call: getID(r), Incarnation: getIncarnation(r)}
	case tagToolResult:
		return agentsession.ToolResult{Seq: r.Int64(), Call: getID(r),
			Status: agentsession.ResultStatus(r.Int64())}
	case tagCancelRequested:
		return agentsession.CancelRequested{Seq: r.Int64()}
	case tagCancelApplied:
		return agentsession.CancelApplied{Seq: r.Int64(), Turn: r.Int64(), Code: agentsession.TurnCode(r.Int64())}
	case tagTurnEnded:
		return agentsession.TurnEnded{Seq: r.Int64(), Turn: r.Int64(), Code: agentsession.TurnCode(r.Int64())}
	case tagCheckpoint:
		return agentsession.Checkpoint{Seq: r.Int64(), CoversTo: r.Int64()}
	case tagLeaseLost:
		return agentsession.LeaseLost{}
	case tagRecovered:
		return agentsession.Recovered{Live: leancodec.ReadList(r, getID), Exited: leancodec.ReadList(r, getID),
			Missing: leancodec.ReadList(r, getID)}
	case tagContextFull:
		return agentsession.ContextFull{Method: r.String()}
	case tagCompactFailed:
		return agentsession.CompactFailed{HistoryRefused: r.Bool(), Stopping: r.Bool(), Interrupted: r.Bool()}
	case tagLimitReached:
		return agentsession.LimitReached{Turn: r.Int64()}
	case tagStopRequested:
		return agentsession.StopRequested{Seq: r.Int64(), Origins: leancodec.ReadList(r, getString)}
	case tagChildrenStopping:
		return agentsession.ChildrenStopping{Seq: r.Int64(), Request: r.Int64(), Children: leancodec.ReadList(r, getChildAsk)}
	case tagChildStopped:
		return agentsession.ChildStopped{Seq: r.Int64(), Child: r.String(), Request: r.Int64()}
	case tagStopComplete:
		return agentsession.StopComplete{Seq: r.Int64(), Request: r.Int64()}
	case tagHoldSet:
		return agentsession.HoldSet{Seq: r.Int64(), Origins: leancodec.ReadList(r, getString)}
	case tagHoldReleased:
		return agentsession.HoldReleased{Seq: r.Int64(), Origin: r.String()}
	case tagProcessesEnded:
		return agentsession.ProcessesEnded{Seq: r.Int64(), Incarnation: getIncarnation(r), Generation: r.Int64(), Cutoff: r.Int64(), Scope: agentsession.EvidenceScope(r.Int64())}
	case tagProcessesLost:
		return agentsession.ProcessesLost{Seq: r.Int64(), Incarnation: getIncarnation(r)}
	case tagCallsFenced:
		return agentsession.CallsFenced{Seq: r.Int64(), Incarnation: getIncarnation(r)}
	case tagEvidenceAsked:
		return agentsession.EvidenceAsked{Seq: r.Int64(), Request: r.Int64(), Unresolved: leancodec.ReadList(r, getIncarnation)}
	case tagCompleteRefused:
		return agentsession.CompleteRefused{Request: r.Int64()}
	case tagRetryStops:
		return agentsession.RetryStops{}
	case tagLaunchReserved:
		return agentsession.LaunchReserved{Seq: r.Int64(), Incarnation: getIncarnation(r)}
	}
	return nil
}

func MarkEvent(p int64, e agentsession.Event) agentsession.Event {
	ms := leancodec.MarkString
	mi := leancodec.MarkInt64
	switch e := e.(type) {
	case agentsession.Opened:
		return agentsession.Opened{Parent: ms(p+1, e.Parent)}
	case agentsession.Input:
		return agentsession.Input{Seq: mi(p+1, e.Seq), Wake: leancodec.MarkBool(p+2, e.Wake)}
	case agentsession.TurnStarted:
		return agentsession.TurnStarted{Seq: mi(p+1, e.Seq), Turn: mi(p+2, e.Turn)}
	case agentsession.Reply:
		return agentsession.Reply{Seq: mi(p+1, e.Seq), Turn: mi(p+2, e.Turn), Step: mi(p+3, e.Step),
			RequestSeq: mi(p+4, e.RequestSeq), Calls: leancodec.MarkList(p+5, e.Calls, MarkToolCall),
			Final: leancodec.MarkBool(p+6, e.Final), Fault: e.Fault}
	case agentsession.ToolPlanned:
		return agentsession.ToolPlanned{Seq: mi(p+1, e.Seq), Call: markID(p+2, e.Call), EndsTurn: leancodec.MarkBool(p+3, e.EndsTurn)}
	case agentsession.ToolStarted:
		return agentsession.ToolStarted{Seq: mi(p+1, e.Seq), Call: markID(p+2, e.Call), Incarnation: markIncarnation(p+3, e.Incarnation)}
	case agentsession.ToolResult:
		return agentsession.ToolResult{Seq: mi(p+1, e.Seq), Call: markID(p+2, e.Call), Status: e.Status}
	case agentsession.CancelRequested:
		return agentsession.CancelRequested{Seq: mi(p+1, e.Seq)}
	case agentsession.CancelApplied:
		return agentsession.CancelApplied{Seq: mi(p+1, e.Seq), Turn: mi(p+2, e.Turn), Code: e.Code}
	case agentsession.TurnEnded:
		return agentsession.TurnEnded{Seq: mi(p+1, e.Seq), Turn: mi(p+2, e.Turn), Code: e.Code}
	case agentsession.Checkpoint:
		return agentsession.Checkpoint{Seq: mi(p+1, e.Seq), CoversTo: mi(p+2, e.CoversTo)}
	case agentsession.Recovered:
		return agentsession.Recovered{Live: leancodec.MarkList(p+1, e.Live, markID),
			Exited: leancodec.MarkList(p+2, e.Exited, markID), Missing: leancodec.MarkList(p+3, e.Missing, markID)}
	case agentsession.ContextFull:
		return agentsession.ContextFull{Method: ms(p+1, e.Method)}
	case agentsession.CompactFailed:
		return agentsession.CompactFailed{HistoryRefused: leancodec.MarkBool(p+1, e.HistoryRefused),
			Stopping:    leancodec.MarkBool(p+2, e.Stopping),
			Interrupted: leancodec.MarkBool(p+3, e.Interrupted)}
	case agentsession.LimitReached:
		return agentsession.LimitReached{Turn: mi(p+1, e.Turn)}
	case agentsession.StopRequested:
		return agentsession.StopRequested{Seq: mi(p+1, e.Seq), Origins: leancodec.MarkList(p+2, e.Origins, markString)}
	case agentsession.ChildrenStopping:
		return agentsession.ChildrenStopping{Seq: mi(p+1, e.Seq), Request: mi(p+2, e.Request), Children: leancodec.MarkList(p+3, e.Children, markChildAsk)}
	case agentsession.ChildStopped:
		return agentsession.ChildStopped{Seq: mi(p+1, e.Seq), Child: ms(p+2, e.Child), Request: mi(p+3, e.Request)}
	case agentsession.StopComplete:
		return agentsession.StopComplete{Seq: mi(p+1, e.Seq), Request: mi(p+2, e.Request)}
	case agentsession.HoldSet:
		return agentsession.HoldSet{Seq: mi(p+1, e.Seq), Origins: leancodec.MarkList(p+2, e.Origins, markString)}
	case agentsession.HoldReleased:
		return agentsession.HoldReleased{Seq: mi(p+1, e.Seq), Origin: ms(p+2, e.Origin)}
	case agentsession.ProcessesEnded:
		return agentsession.ProcessesEnded{Seq: mi(p+1, e.Seq), Incarnation: markIncarnation(p+2, e.Incarnation), Generation: mi(p+3, e.Generation), Cutoff: mi(p+4, e.Cutoff), Scope: e.Scope}
	case agentsession.ProcessesLost:
		return agentsession.ProcessesLost{Seq: mi(p+1, e.Seq), Incarnation: markIncarnation(p+2, e.Incarnation)}
	case agentsession.CallsFenced:
		return agentsession.CallsFenced{Seq: mi(p+1, e.Seq), Incarnation: markIncarnation(p+2, e.Incarnation)}
	case agentsession.EvidenceAsked:
		return agentsession.EvidenceAsked{Seq: mi(p+1, e.Seq), Request: mi(p+2, e.Request), Unresolved: leancodec.MarkList(p+3, e.Unresolved, markIncarnation)}
	case agentsession.CompleteRefused:
		return agentsession.CompleteRefused{Request: mi(p+1, e.Request)}
	case agentsession.LaunchReserved:
		return agentsession.LaunchReserved{Seq: mi(p+1, e.Seq), Incarnation: markIncarnation(p+2, e.Incarnation)}
	}
	return e
}
