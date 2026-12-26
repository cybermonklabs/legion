package leancopy

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leancodec"
)

// The type numbers of the copy's round trip (Cores/AgentSession/Link.lean), then the numbers that
// answer its two rules outside Step.
const (
	KindState uint32 = iota
	KindCall
	KindToolCall
	KindEvent
	KindEffect
	KindAccept
	KindAdmit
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
)

const (
	tagStartTurn = iota
	tagCallModel
	tagPlanTool
	tagRunTool
	tagKillTool
	tagApplyCancel
	tagMarkMayHaveRun
	tagAttach
	tagEndTurn
	tagCompact
	_
	_
	tagCompactSkipped
	tagEndProcesses
	tagCompleteStop
)

func EncodeEvent(e agentsession.Event) []byte {
	var w leancodec.Writer
	PutEvent(&w, e)
	return w.Bytes()
}

// EncodeStep is what the copy's step answers: the next state, then the effects.
func EncodeStep(s agentsession.State, effects []agentsession.Effect) []byte {
	var w leancodec.Writer
	PutState(&w, s)
	leancodec.List(&w, effects, PutEffect)
	return w.Bytes()
}

// DecodeStep reads what EncodeStep writes; an empty list reads as nil.
func DecodeStep(b []byte) (agentsession.State, []agentsession.Effect, error) {
	r := leancodec.NewReader(b)
	s := GetState(r)
	effects := leancodec.ReadList(r, GetEffect)
	return s, effects, r.Done()
}

func PutCall(w *leancodec.Writer, c agentsession.Call) {
	w.String(string(c.ID))
	w.Int64(int64(c.Placement))
	w.Int64(c.Turn)
	w.Int64(int64(c.Status))
	w.Int64(c.Opened)
	w.Int64(c.Closed)
	w.Bool(c.EndsTurn)
}

func GetCall(r *leancodec.Reader) agentsession.Call {
	return agentsession.Call{ID: agentsession.CallID(r.String()),
		Placement: agentsession.Placement(r.Int64()), Turn: r.Int64(),
		Status: agentsession.CallStatus(r.Int64()), Opened: r.Int64(), Closed: r.Int64(), EndsTurn: r.Bool()}
}

func MarkCall(p int64, c agentsession.Call) agentsession.Call {
	return agentsession.Call{ID: agentsession.CallID(leancodec.MarkString(p+1, string(c.ID))), Placement: c.Placement,
		Turn: leancodec.MarkInt64(p+3, c.Turn), Status: c.Status, Opened: leancodec.MarkInt64(p+5, c.Opened),
		Closed: leancodec.MarkInt64(p+6, c.Closed), EndsTurn: leancodec.MarkBool(p+7, c.EndsTurn)}
}

func PutToolCall(w *leancodec.Writer, c agentsession.ToolCall) {
	w.String(string(c.ID))
	w.Int64(int64(c.Placement))
}

func GetToolCall(r *leancodec.Reader) agentsession.ToolCall {
	return agentsession.ToolCall{ID: agentsession.CallID(r.String()),
		Placement: agentsession.Placement(r.Int64())}
}

func MarkToolCall(p int64, c agentsession.ToolCall) agentsession.ToolCall {
	return agentsession.ToolCall{ID: agentsession.CallID(leancodec.MarkString(p+1, string(c.ID))), Placement: c.Placement}
}

func putInt(w *leancodec.Writer, v int64) { w.Int64(v) }

func getInt(r *leancodec.Reader) int64 { return r.Int64() }

func markInt(p, v int64) int64 { return leancodec.MarkInt64(p, v) }

func putID(w *leancodec.Writer, id agentsession.CallID) { w.String(string(id)) }

func getID(r *leancodec.Reader) agentsession.CallID { return agentsession.CallID(r.String()) }

func markID(p int64, id agentsession.CallID) agentsession.CallID {
	return agentsession.CallID(leancodec.MarkString(p, string(id)))
}

func putString(w *leancodec.Writer, s string) { w.String(s) }
func getString(r *leancodec.Reader) string { return r.String() }
func markString(p int64, s string) string { return leancodec.MarkString(p, s) }

func putStop(w *leancodec.Writer, s agentsession.Stop) {
	w.Int64(s.Seq)
	w.Bool(s.Asked)
	w.Bool(s.Completing)
	leancodec.List(w, s.Settled, putInt)
}

func getStop(r *leancodec.Reader) agentsession.Stop {
	return agentsession.Stop{Seq: r.Int64(), Asked: r.Bool(), Completing: r.Bool(), Settled: leancodec.ReadList(r, getInt)}
}

func markStop(p int64, s agentsession.Stop) agentsession.Stop {
	return agentsession.Stop{Seq: leancodec.MarkInt64(p+1, s.Seq), Asked: leancodec.MarkBool(p+2, s.Asked),
		Completing: leancodec.MarkBool(p+3, s.Completing), Settled: leancodec.MarkList(p+4, s.Settled, markInt)}
}

func putChildAsk(w *leancodec.Writer, c agentsession.ChildAsk) {
	w.String(c.Child)
	w.Int64(c.Request)
}

func getChildAsk(r *leancodec.Reader) agentsession.ChildAsk {
	return agentsession.ChildAsk{Child: r.String(), Request: r.Int64()}
}

func markChildAsk(p int64, c agentsession.ChildAsk) agentsession.ChildAsk {
	return agentsession.ChildAsk{Child: leancodec.MarkString(p+1, c.Child), Request: leancodec.MarkInt64(p+2, c.Request)}
}

func putIncarnation(w *leancodec.Writer, i agentsession.Incarnation) {
	w.String(i.Executor)
	w.String(i.ID)
}

func getIncarnation(r *leancodec.Reader) agentsession.Incarnation {
	return agentsession.Incarnation{Executor: r.String(), ID: r.String()}
}

func markIncarnation(p int64, i agentsession.Incarnation) agentsession.Incarnation {
	return agentsession.Incarnation{Executor: leancodec.MarkString(p+1, i.Executor), ID: leancodec.MarkString(p+2, i.ID)}
}

func putEvidenceWait(w *leancodec.Writer, e agentsession.EvidenceWait) {
	putIncarnation(w, e.Incarnation)
	w.Int64(e.LastStarted)
	w.Int64(e.Covered)
	w.Bool(e.Lost)
}

func getEvidenceWait(r *leancodec.Reader) agentsession.EvidenceWait {
	return agentsession.EvidenceWait{Incarnation: getIncarnation(r), LastStarted: r.Int64(), Covered: r.Int64(), Lost: r.Bool()}
}

func markEvidenceWait(p int64, e agentsession.EvidenceWait) agentsession.EvidenceWait {
	return agentsession.EvidenceWait{Incarnation: markIncarnation(p+1, e.Incarnation),
		LastStarted: leancodec.MarkInt64(p+2, e.LastStarted), Covered: leancodec.MarkInt64(p+3, e.Covered),
		Lost: leancodec.MarkBool(p+4, e.Lost)}
}

func PutState(w *leancodec.Writer, s agentsession.State) {
	w.Int64(s.Seq)
	w.String(s.Parent)
	w.Int64(s.Turn)
	w.Int64(int64(s.Phase))
	w.Int64(int64(s.Code))
	w.String(string(s.EndedBy))
	w.Int64(s.Step)
	w.Bool(s.Calling)
	w.Int64(int64(s.Cancel))
	leancodec.List(w, s.Started, putInt)
	leancodec.List(w, s.Taken, putInt)
	leancodec.List(w, s.Joined, putInt)
	leancodec.List(w, s.Waiting, putInt)
	leancodec.List(w, s.Calls, PutCall)
	w.Int64(s.Floor)
	w.Bool(s.Compacting)
	w.String(s.Method)
	w.Int64(s.CoversTo)
	leancodec.List(w, s.Stops, putStop)
	leancodec.List(w, s.Awaiting, putChildAsk)
	leancodec.List(w, s.Held, putString)
	leancodec.List(w, s.AwaitingEvidence, putEvidenceWait)
	w.Int64(s.Asking)
	w.Int64(s.EvidenceRound)
	w.Bool(s.Lost)
	w.Int64(s.Shown)
}

func GetState(r *leancodec.Reader) agentsession.State {
	return agentsession.State{
		Seq:        r.Int64(),
		Parent:     r.String(),
		Turn:       r.Int64(),
		Phase:      agentsession.Phase(r.Int64()),
		Code:       agentsession.TurnCode(r.Int64()),
		EndedBy:    agentsession.CallID(r.String()),
		Step:       r.Int64(),
		Calling:    r.Bool(),
		Cancel:     agentsession.CancelState(r.Int64()),
		Started:    leancodec.ReadList(r, getInt),
		Taken:      leancodec.ReadList(r, getInt),
		Joined:     leancodec.ReadList(r, getInt),
		Waiting:    leancodec.ReadList(r, getInt),
		Calls:      leancodec.ReadList(r, GetCall),
		Floor:      r.Int64(),
		Compacting: r.Bool(),
		Method:     r.String(),
		CoversTo:   r.Int64(),
		Stops:      leancodec.ReadList(r, getStop),
		Awaiting:   leancodec.ReadList(r, getChildAsk),
		Held:       leancodec.ReadList(r, getString),
		AwaitingEvidence: leancodec.ReadList(r, getEvidenceWait),
		Asking: r.Int64(),
		EvidenceRound: r.Int64(),
		Lost:       r.Bool(),
		Shown:      r.Int64(),
	}
}

func MarkState(p int64, s agentsession.State) agentsession.State {
	return agentsession.State{
		Seq:        leancodec.MarkInt64(p+1, s.Seq),
		Parent:     leancodec.MarkString(p+2, s.Parent),
		Turn:       leancodec.MarkInt64(p+3, s.Turn),
		Phase:      s.Phase,
		Code:       s.Code,
		EndedBy:    markID(p+6, s.EndedBy),
		Step:       leancodec.MarkInt64(p+7, s.Step),
		Calling:    leancodec.MarkBool(p+8, s.Calling),
		Cancel:     s.Cancel,
		Started:    leancodec.MarkList(p+10, s.Started, markInt),
		Taken:      leancodec.MarkList(p+11, s.Taken, markInt),
		Joined:     leancodec.MarkList(p+12, s.Joined, markInt),
		Waiting:    leancodec.MarkList(p+13, s.Waiting, markInt),
		Calls:      leancodec.MarkList(p+14, s.Calls, MarkCall),
		Floor:      leancodec.MarkInt64(p+15, s.Floor),
		Compacting: leancodec.MarkBool(p+16, s.Compacting),
		Method:     leancodec.MarkString(p+17, s.Method),
		CoversTo:   leancodec.MarkInt64(p+18, s.CoversTo),
		Stops: leancodec.MarkList(p+19, s.Stops, markStop),
		Awaiting: leancodec.MarkList(p+20, s.Awaiting, markChildAsk),
		Held: leancodec.MarkList(p+21, s.Held, markString),
		AwaitingEvidence: leancodec.MarkList(p+22, s.AwaitingEvidence, markEvidenceWait),
		Asking: leancodec.MarkInt64(p+23, s.Asking),
		EvidenceRound: leancodec.MarkInt64(p+24, s.EvidenceRound),
		Lost: leancodec.MarkBool(p+25, s.Lost),
		Shown: leancodec.MarkInt64(p+26, s.Shown),
	}
}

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
	case agentsession.LimitReached:
		w.Int64(tagLimitReached)
		w.Int64(e.Turn)
	case agentsession.StopRequested:
		w.Int64(tagStopRequested); w.Int64(e.Seq); leancodec.List(w, e.Origins, putString)
	case agentsession.ChildrenStopping:
		w.Int64(tagChildrenStopping); w.Int64(e.Seq); w.Int64(e.Request); leancodec.List(w, e.Children, putChildAsk)
	case agentsession.ChildStopped:
		w.Int64(tagChildStopped); w.Int64(e.Seq); w.String(e.Child); w.Int64(e.Request)
	case agentsession.StopComplete:
		w.Int64(tagStopComplete); w.Int64(e.Seq); w.Int64(e.Request)
	case agentsession.HoldSet:
		w.Int64(tagHoldSet); w.Int64(e.Seq); leancodec.List(w, e.Origins, putString)
	case agentsession.HoldReleased:
		w.Int64(tagHoldReleased); w.Int64(e.Seq); w.String(e.Origin)
	case agentsession.ProcessesEnded:
		w.Int64(tagProcessesEnded); w.Int64(e.Seq); putIncarnation(w, e.Incarnation)
		w.Int64(e.Generation); w.Int64(e.Cutoff); w.Int64(int64(e.Scope))
	case agentsession.ProcessesLost:
		w.Int64(tagProcessesLost); w.Int64(e.Seq); putIncarnation(w, e.Incarnation)
	case agentsession.CallsFenced:
		w.Int64(tagCallsFenced); w.Int64(e.Seq); putIncarnation(w, e.Incarnation)
	case agentsession.EvidenceAsked:
		w.Int64(tagEvidenceAsked); w.Int64(e.Seq); w.Int64(e.Request); leancodec.List(w, e.Unresolved, putIncarnation)
	case agentsession.CompleteRefused:
		w.Int64(tagCompleteRefused); w.Int64(e.Request)
	case agentsession.RetryStops:
		w.Int64(tagRetryStops)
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
		return agentsession.CompactFailed{HistoryRefused: r.Bool(), Stopping: r.Bool()}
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
			Stopping: leancodec.MarkBool(p+2, e.Stopping)}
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
	}
	return e
}

func PutEffect(w *leancodec.Writer, e agentsession.Effect) {
	switch e := e.(type) {
	case agentsession.StartTurn:
		w.Int64(tagStartTurn)
		w.Int64(e.Turn)
		leancodec.List(w, e.Inputs, putInt)
	case agentsession.CallModel:
		w.Int64(tagCallModel)
		w.Int64(e.Turn)
		w.Int64(e.Step)
	case agentsession.PlanTool:
		w.Int64(tagPlanTool)
		w.String(string(e.Call))
		w.Int64(int64(e.Placement))
	case agentsession.RunTool:
		w.Int64(tagRunTool)
		w.String(string(e.Call))
	case agentsession.KillTool:
		w.Int64(tagKillTool)
		w.String(string(e.Call))
	case agentsession.ApplyCancel:
		w.Int64(tagApplyCancel)
		w.Int64(e.Turn)
		leancodec.List(w, e.Kill, putID)
		w.Int64(int64(e.Code))
	case agentsession.MarkMayHaveRun:
		w.Int64(tagMarkMayHaveRun)
		w.String(string(e.Call))
	case agentsession.Attach:
		w.Int64(tagAttach)
		w.String(string(e.Call))
	case agentsession.EndTurn:
		w.Int64(tagEndTurn)
		w.Int64(int64(e.Code))
		leancodec.List(w, e.Inputs, putInt)
		w.String(string(e.EndedBy))
	case agentsession.Compact:
		w.Int64(tagCompact)
		w.String(e.Method)
		w.Int64(e.CoversTo)
	case agentsession.CompactSkipped:
		w.Int64(tagCompactSkipped)
		w.String(e.Reason)
	case agentsession.EndProcesses:
		w.Int64(tagEndProcesses); w.Int64(e.Request); leancodec.List(w, e.Incarnations, putIncarnation)
	case agentsession.CompleteStop:
		w.Int64(tagCompleteStop); w.Int64(e.Request); leancodec.List(w, e.Settled, putInt)
	default:
		panic(fmt.Sprintf("leancopy: no encoding of the effect %T", e))
	}
}

func GetEffect(r *leancodec.Reader) agentsession.Effect {
	switch r.Int64() {
	case tagStartTurn:
		return agentsession.StartTurn{Turn: r.Int64(), Inputs: leancodec.ReadList(r, getInt)}
	case tagCallModel:
		return agentsession.CallModel{Turn: r.Int64(), Step: r.Int64()}
	case tagPlanTool:
		return agentsession.PlanTool{Call: getID(r), Placement: agentsession.Placement(r.Int64())}
	case tagRunTool:
		return agentsession.RunTool{Call: getID(r)}
	case tagKillTool:
		return agentsession.KillTool{Call: getID(r)}
	case tagApplyCancel:
		return agentsession.ApplyCancel{Turn: r.Int64(), Kill: leancodec.ReadList(r, getID),
			Code: agentsession.TurnCode(r.Int64())}
	case tagMarkMayHaveRun:
		return agentsession.MarkMayHaveRun{Call: getID(r)}
	case tagAttach:
		return agentsession.Attach{Call: getID(r)}
	case tagEndTurn:
		return agentsession.EndTurn{Code: agentsession.TurnCode(r.Int64()),
			Inputs: leancodec.ReadList(r, getInt), EndedBy: getID(r)}
	case tagCompact:
		return agentsession.Compact{Method: r.String(), CoversTo: r.Int64()}
	case tagCompactSkipped:
		return agentsession.CompactSkipped{Reason: r.String()}
	case tagEndProcesses:
		return agentsession.EndProcesses{Request: r.Int64(), Incarnations: leancodec.ReadList(r, getIncarnation)}
	case tagCompleteStop:
		return agentsession.CompleteStop{Request: r.Int64(), Settled: leancodec.ReadList(r, getInt)}
	}
	return nil
}

func MarkEffect(p int64, e agentsession.Effect) agentsession.Effect {
	ms := leancodec.MarkString
	mi := leancodec.MarkInt64
	switch e := e.(type) {
	case agentsession.StartTurn:
		return agentsession.StartTurn{Turn: mi(p+1, e.Turn), Inputs: leancodec.MarkList(p+2, e.Inputs, markInt)}
	case agentsession.CallModel:
		return agentsession.CallModel{Turn: mi(p+1, e.Turn), Step: mi(p+2, e.Step)}
	case agentsession.PlanTool:
		return agentsession.PlanTool{Call: markID(p+1, e.Call), Placement: e.Placement}
	case agentsession.RunTool:
		return agentsession.RunTool{Call: markID(p+1, e.Call)}
	case agentsession.KillTool:
		return agentsession.KillTool{Call: markID(p+1, e.Call)}
	case agentsession.ApplyCancel:
		return agentsession.ApplyCancel{Turn: mi(p+1, e.Turn), Kill: leancodec.MarkList(p+2, e.Kill, markID),
			Code: e.Code}
	case agentsession.MarkMayHaveRun:
		return agentsession.MarkMayHaveRun{Call: markID(p+1, e.Call)}
	case agentsession.Attach:
		return agentsession.Attach{Call: markID(p+1, e.Call)}
	case agentsession.EndTurn:
		return agentsession.EndTurn{Code: e.Code, Inputs: leancodec.MarkList(p+2, e.Inputs, markInt),
			EndedBy: markID(p+3, e.EndedBy)}
	case agentsession.Compact:
		return agentsession.Compact{Method: ms(p+1, e.Method), CoversTo: mi(p+2, e.CoversTo)}
	case agentsession.CompactSkipped:
		return agentsession.CompactSkipped{Reason: ms(p+1, e.Reason)}
	case agentsession.EndProcesses:
		return agentsession.EndProcesses{Request: mi(p+1, e.Request), Incarnations: leancodec.MarkList(p+2, e.Incarnations, markIncarnation)}
	case agentsession.CompleteStop:
		return agentsession.CompleteStop{Request: mi(p+1, e.Request), Settled: leancodec.MarkList(p+2, e.Settled, markInt)}
	}
	return e
}

// AcceptCase is what the comparison asks the copy's accept: a head, a write and the database clock.
type AcceptCase struct {
	Head agentsession.Head
	W    agentsession.Write
	Now  int64
}

func PutAcceptCase(w *leancodec.Writer, c AcceptCase) {
	w.Int64(c.Head.Epoch)
	w.Int64(c.Head.ExpiresAt)
	w.Int64(c.W.Epoch)
	w.Int64(c.Now)
}

func PutEntry(w *leancodec.Writer, e agentsession.Entry) {
	w.Int64(e.Seq)
	w.Bool(e.Dup)
}

func GetAck(r *leancodec.Reader) agentsession.Ack {
	return agentsession.Ack{Seq: r.Int64(), Dup: r.Bool()}
}
