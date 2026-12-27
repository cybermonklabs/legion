package leancopy

import (
	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leancodec"
)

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
func getString(r *leancodec.Reader) string    { return r.String() }
func markString(p int64, s string) string     { return leancodec.MarkString(p, s) }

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
		Seq:              r.Int64(),
		Parent:           r.String(),
		Turn:             r.Int64(),
		Phase:            agentsession.Phase(r.Int64()),
		Code:             agentsession.TurnCode(r.Int64()),
		EndedBy:          agentsession.CallID(r.String()),
		Step:             r.Int64(),
		Calling:          r.Bool(),
		Cancel:           agentsession.CancelState(r.Int64()),
		Started:          leancodec.ReadList(r, getInt),
		Taken:            leancodec.ReadList(r, getInt),
		Joined:           leancodec.ReadList(r, getInt),
		Waiting:          leancodec.ReadList(r, getInt),
		Calls:            leancodec.ReadList(r, GetCall),
		Floor:            r.Int64(),
		Compacting:       r.Bool(),
		Method:           r.String(),
		CoversTo:         r.Int64(),
		Stops:            leancodec.ReadList(r, getStop),
		Awaiting:         leancodec.ReadList(r, getChildAsk),
		Held:             leancodec.ReadList(r, getString),
		AwaitingEvidence: leancodec.ReadList(r, getEvidenceWait),
		Asking:           r.Int64(),
		EvidenceRound:    r.Int64(),
		Lost:             r.Bool(),
		Shown:            r.Int64(),
	}
}

func MarkState(p int64, s agentsession.State) agentsession.State {
	return agentsession.State{
		Seq:              leancodec.MarkInt64(p+1, s.Seq),
		Parent:           leancodec.MarkString(p+2, s.Parent),
		Turn:             leancodec.MarkInt64(p+3, s.Turn),
		Phase:            s.Phase,
		Code:             s.Code,
		EndedBy:          markID(p+6, s.EndedBy),
		Step:             leancodec.MarkInt64(p+7, s.Step),
		Calling:          leancodec.MarkBool(p+8, s.Calling),
		Cancel:           s.Cancel,
		Started:          leancodec.MarkList(p+10, s.Started, markInt),
		Taken:            leancodec.MarkList(p+11, s.Taken, markInt),
		Joined:           leancodec.MarkList(p+12, s.Joined, markInt),
		Waiting:          leancodec.MarkList(p+13, s.Waiting, markInt),
		Calls:            leancodec.MarkList(p+14, s.Calls, MarkCall),
		Floor:            leancodec.MarkInt64(p+15, s.Floor),
		Compacting:       leancodec.MarkBool(p+16, s.Compacting),
		Method:           leancodec.MarkString(p+17, s.Method),
		CoversTo:         leancodec.MarkInt64(p+18, s.CoversTo),
		Stops:            leancodec.MarkList(p+19, s.Stops, markStop),
		Awaiting:         leancodec.MarkList(p+20, s.Awaiting, markChildAsk),
		Held:             leancodec.MarkList(p+21, s.Held, markString),
		AwaitingEvidence: leancodec.MarkList(p+22, s.AwaitingEvidence, markEvidenceWait),
		Asking:           leancodec.MarkInt64(p+23, s.Asking),
		EvidenceRound:    leancodec.MarkInt64(p+24, s.EvidenceRound),
		Lost:             leancodec.MarkBool(p+25, s.Lost),
		Shown:            leancodec.MarkInt64(p+26, s.Shown),
	}
}
