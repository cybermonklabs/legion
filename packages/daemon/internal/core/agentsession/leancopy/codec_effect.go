package leancopy

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leancodec"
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
		w.Int64(tagEndProcesses)
		w.Int64(e.Request)
		leancodec.List(w, e.Incarnations, putIncarnation)
	case agentsession.CompleteStop:
		w.Int64(tagCompleteStop)
		w.Int64(e.Request)
		leancodec.List(w, e.Settled, putInt)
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
