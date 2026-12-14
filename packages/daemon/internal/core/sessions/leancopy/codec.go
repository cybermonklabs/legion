// The C1 encoding of each type of internal/core/sessions: its fields in declaration order, as
// Cores/Sessions/Codec.lean writes them. A field added to a Go type is added here and in the copy.

package leancopy

import (
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// Types lists each struct of the core in the order of the copy's roundtrip type numbers.
var Types = []Type{
	{Name: "Target", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 0, Values[sessions.Target](n, seed), PutTarget, GetTarget, MarkTarget)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Target](n, seed), PutTarget, GetTarget)
	}},
	{Name: "SavedCopy", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 1, Values[sessions.SavedCopy](n, seed), PutSavedCopy, GetSavedCopy, MarkSavedCopy)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.SavedCopy](n, seed), PutSavedCopy, GetSavedCopy)
	}},
	{Name: "Op", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 2, Values[sessions.Op](n, seed), PutOp, GetOp, MarkOp)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Op](n, seed), PutOp, GetOp)
	}},
	{Name: "Issue", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 3, Values[sessions.Issue](n, seed), PutIssue, GetIssue, MarkIssue)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Issue](n, seed), PutIssue, GetIssue)
	}},
	{Name: "Want", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 4, Values[sessions.Want](n, seed), PutWant, GetWant, MarkWant)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Want](n, seed), PutWant, GetWant)
	}},
	{Name: "Conversation", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 5, Values[sessions.Conversation](n, seed), PutConversation, GetConversation, MarkConversation)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Conversation](n, seed), PutConversation, GetConversation)
	}},
	{Name: "Replace", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 6, Values[sessions.Replace](n, seed), PutReplace, GetReplace, MarkReplace)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Replace](n, seed), PutReplace, GetReplace)
	}},
	{Name: "Work", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 7, Values[sessions.Work](n, seed), PutWork, GetWork, MarkWork)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Work](n, seed), PutWork, GetWork)
	}},
	{Name: "Facts", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 8, Values[sessions.Facts](n, seed), PutFacts, GetFacts, MarkFacts)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Facts](n, seed), PutFacts, GetFacts)
	}},
	{Name: "Agent", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 9, Values[sessions.Agent](n, seed), PutAgent, GetAgent, MarkAgent)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Agent](n, seed), PutAgent, GetAgent)
	}},
	{Name: "PodHold", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 10, Values[sessions.PodHold](n, seed), PutPodHold, GetPodHold, MarkPodHold)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.PodHold](n, seed), PutPodHold, GetPodHold)
	}},
	{Name: "Wait", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 11, Values[sessions.Wait](n, seed), PutWait, GetWait, MarkWait)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Wait](n, seed), PutWait, GetWait)
	}},
	{Name: "Pending", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 12, Values[sessions.Pending](n, seed), PutPending, GetPending, MarkPending)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Pending](n, seed), PutPending, GetPending)
	}},
	{Name: "State", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 13, Values[sessions.State](n, seed), PutState, GetState, MarkState)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.State](n, seed), PutState, GetState)
	}},
	{Name: "Limits", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 14, Values[sessions.Limits](n, seed), PutLimits, GetLimits, MarkLimits)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Limits](n, seed), PutLimits, GetLimits)
	}},
	{Name: "Desired", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 15, Values[sessions.Desired](n, seed), PutDesired, GetDesired, MarkDesired)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Desired](n, seed), PutDesired, GetDesired)
	}},
	{Name: "IssueFacts", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 16, Values[sessions.IssueFacts](n, seed), PutIssueFacts, GetIssueFacts, MarkIssueFacts)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.IssueFacts](n, seed), PutIssueFacts, GetIssueFacts)
	}},
	{Name: "Admitted", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 17, Values[sessions.Admitted](n, seed), PutAdmitted, GetAdmitted, MarkAdmitted)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Admitted](n, seed), PutAdmitted, GetAdmitted)
	}},
	{Name: "ReplacePod", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 18, Values[sessions.ReplacePod](n, seed), PutReplacePod, GetReplacePod, MarkReplacePod)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.ReplacePod](n, seed), PutReplacePod, GetReplacePod)
	}},
	{Name: "Drift", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 19, Values[sessions.Drift](n, seed), PutDrift, GetDrift, MarkDrift)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Drift](n, seed), PutDrift, GetDrift)
	}},
	{Name: "PodSeen", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 20, Values[sessions.PodSeen](n, seed), PutPodSeen, GetPodSeen, MarkPodSeen)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.PodSeen](n, seed), PutPodSeen, GetPodSeen)
	}},
	{Name: "Need", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 21, Values[sessions.Need](n, seed), PutNeed, GetNeed, MarkNeed)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Need](n, seed), PutNeed, GetNeed)
	}},
	{Name: "Retry", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 22, Values[sessions.Retry](n, seed), PutRetry, GetRetry, MarkRetry)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Retry](n, seed), PutRetry, GetRetry)
	}},
	{Name: "WaitDeclared", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 23, Values[sessions.WaitDeclared](n, seed), PutWaitDeclared, GetWaitDeclared, MarkWaitDeclared)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.WaitDeclared](n, seed), PutWaitDeclared, GetWaitDeclared)
	}},
	{Name: "WaitEnded", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 24, Values[sessions.WaitEnded](n, seed), PutWaitEnded, GetWaitEnded, MarkWaitEnded)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.WaitEnded](n, seed), PutWaitEnded, GetWaitEnded)
	}},
	{Name: "Asked", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 25, Values[sessions.Asked](n, seed), PutAsked, GetAsked, MarkAsked)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Asked](n, seed), PutAsked, GetAsked)
	}},
	{Name: "Ended", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 26, Values[sessions.Ended](n, seed), PutEnded, GetEnded, MarkEnded)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Ended](n, seed), PutEnded, GetEnded)
	}},
	{Name: "PodEnded", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 27, Values[sessions.PodEnded](n, seed), PutPodEnded, GetPodEnded, MarkPodEnded)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.PodEnded](n, seed), PutPodEnded, GetPodEnded)
	}},
	{Name: "Process", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 28, Values[sessions.Process](n, seed), PutProcess, GetProcess, MarkProcess)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Process](n, seed), PutProcess, GetProcess)
	}},
	{Name: "Inventory", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 29, Values[sessions.Inventory](n, seed), PutInventory, GetInventory, MarkInventory)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Inventory](n, seed), PutInventory, GetInventory)
	}},
	{Name: "Stale", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 30, Values[sessions.Stale](n, seed), PutStale, GetStale, MarkStale)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Stale](n, seed), PutStale, GetStale)
	}},
	{Name: "Registered", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 31, Values[sessions.Registered](n, seed), PutRegistered, GetRegistered, MarkRegistered)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Registered](n, seed), PutRegistered, GetRegistered)
	}},
	{Name: "RegisterRefused", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 32, Values[sessions.RegisterRefused](n, seed), PutRegisterRefused, GetRegisterRefused, MarkRegisterRefused)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.RegisterRefused](n, seed), PutRegisterRefused, GetRegisterRefused)
	}},
	{Name: "AgentLaunch", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 33, Values[sessions.AgentLaunch](n, seed), PutAgentLaunch, GetAgentLaunch, MarkAgentLaunch)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.AgentLaunch](n, seed), PutAgentLaunch, GetAgentLaunch)
	}},
	{Name: "Spawned", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 34, Values[sessions.Spawned](n, seed), PutSpawned, GetSpawned, MarkSpawned)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Spawned](n, seed), PutSpawned, GetSpawned)
	}},
	{Name: "StartRefused", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 35, Values[sessions.StartRefused](n, seed), PutStartRefused, GetStartRefused, MarkStartRefused)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.StartRefused](n, seed), PutStartRefused, GetStartRefused)
	}},
	{Name: "Stopped", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 36, Values[sessions.Stopped](n, seed), PutStopped, GetStopped, MarkStopped)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Stopped](n, seed), PutStopped, GetStopped)
	}},
	{Name: "Frozen", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 37, Values[sessions.Frozen](n, seed), PutFrozen, GetFrozen, MarkFrozen)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Frozen](n, seed), PutFrozen, GetFrozen)
	}},
	{Name: "Thawed", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 38, Values[sessions.Thawed](n, seed), PutThawed, GetThawed, MarkThawed)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Thawed](n, seed), PutThawed, GetThawed)
	}},
	{Name: "Saved", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 39, Values[sessions.Saved](n, seed), PutSaved, GetSaved, MarkSaved)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Saved](n, seed), PutSaved, GetSaved)
	}},
	{Name: "Released", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 40, Values[sessions.Released](n, seed), PutReleased, GetReleased, MarkReleased)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Released](n, seed), PutReleased, GetReleased)
	}},
	{Name: "Restored", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 41, Values[sessions.Restored](n, seed), PutRestored, GetRestored, MarkRestored)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Restored](n, seed), PutRestored, GetRestored)
	}},
	{Name: "ReplaceAsked", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 42, Values[sessions.ReplaceAsked](n, seed), PutReplaceAsked, GetReplaceAsked, MarkReplaceAsked)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.ReplaceAsked](n, seed), PutReplaceAsked, GetReplaceAsked)
	}},
	{Name: "Fail", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 43, Values[sessions.Fail](n, seed), PutFail, GetFail, MarkFail)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Fail](n, seed), PutFail, GetFail)
	}},
	{Name: "WorkPoint", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 44, Values[sessions.WorkPoint](n, seed), PutWorkPoint, GetWorkPoint, MarkWorkPoint)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.WorkPoint](n, seed), PutWorkPoint, GetWorkPoint)
	}},
	{Name: "ReleaseKept", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 45, Values[sessions.ReleaseKept](n, seed), PutReleaseKept, GetReleaseKept, MarkReleaseKept)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.ReleaseKept](n, seed), PutReleaseKept, GetReleaseKept)
	}},
	{Name: "Event", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 46, Values[sessions.Event](n, seed), PutEvent, GetEvent, MarkEvent)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Event](n, seed), PutEvent, GetEvent)
	}},
	{Name: "StartSession", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 47, Values[sessions.StartSession](n, seed), PutStartSession, GetStartSession, MarkStartSession)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.StartSession](n, seed), PutStartSession, GetStartSession)
	}},
	{Name: "StopSession", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 48, Values[sessions.StopSession](n, seed), PutStopSession, GetStopSession, MarkStopSession)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.StopSession](n, seed), PutStopSession, GetStopSession)
	}},
	{Name: "PodWork", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 49, Values[sessions.PodWork](n, seed), PutPodWork, GetPodWork, MarkPodWork)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.PodWork](n, seed), PutPodWork, GetPodWork)
	}},
	{Name: "SavedWork", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 50, Values[sessions.SavedWork](n, seed), PutSavedWork, GetSavedWork, MarkSavedWork)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.SavedWork](n, seed), PutSavedWork, GetSavedWork)
	}},
	{Name: "Up", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 51, Values[sessions.Up](n, seed), PutUp, GetUp, MarkUp)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Up](n, seed), PutUp, GetUp)
	}},
	{Name: "Down", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 52, Values[sessions.Down](n, seed), PutDown, GetDown, MarkDown)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Down](n, seed), PutDown, GetDown)
	}},
	{Name: "AgentFacts", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 53, Values[sessions.AgentFacts](n, seed), PutAgentFacts, GetAgentFacts, MarkAgentFacts)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.AgentFacts](n, seed), PutAgentFacts, GetAgentFacts)
	}},
	{Name: "Tell", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 54, Values[sessions.Tell](n, seed), PutTell, GetTell, MarkTell)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Tell](n, seed), PutTell, GetTell)
	}},
	{Name: "Wake", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 55, Values[sessions.Wake](n, seed), PutWake, GetWake, MarkWake)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Wake](n, seed), PutWake, GetWake)
	}},
	{Name: "Effect", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 56, Values[sessions.Effect](n, seed), PutEffect, GetEffect, MarkEffect)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Effect](n, seed), PutEffect, GetEffect)
	}},
	{Name: "Refusal", Check: func(m leanlink.Module, n int, seed uint64) error {
		return leancodec.RoundTrip(m, 57, Values[sessions.Refusal](n, seed), PutRefusal, GetRefusal, MarkRefusal)
	}, Local: func(n int, seed uint64) error {
		return localRoundTrip(Values[sessions.Refusal](n, seed), PutRefusal, GetRefusal)
	}},
}

func PutTarget(w *leancodec.Writer, v sessions.Target) {
	w.String(v.Pod)
	w.String(v.PodUID)
	w.String(v.Volume)
}

func GetTarget(r *leancodec.Reader) sessions.Target {
	return sessions.Target{
		Pod:    r.String(),
		PodUID: r.String(),
		Volume: r.String(),
	}
}

func MarkTarget(p int64, v sessions.Target) sessions.Target {
	return sessions.Target{
		Pod:    leancodec.MarkString(p+1, v.Pod),
		PodUID: leancodec.MarkString(p+2, v.PodUID),
		Volume: leancodec.MarkString(p+3, v.Volume),
	}
}

func PutSavedCopy(w *leancodec.Writer, v sessions.SavedCopy) {
	w.String(v.Copy)
	w.String(v.Ref)
	w.String(v.Commit)
}

func GetSavedCopy(r *leancodec.Reader) sessions.SavedCopy {
	return sessions.SavedCopy{
		Copy:   r.String(),
		Ref:    r.String(),
		Commit: r.String(),
	}
}

func MarkSavedCopy(p int64, v sessions.SavedCopy) sessions.SavedCopy {
	return sessions.SavedCopy{
		Copy:   leancodec.MarkString(p+1, v.Copy),
		Ref:    leancodec.MarkString(p+2, v.Ref),
		Commit: leancodec.MarkString(p+3, v.Commit),
	}
}

func PutOp(w *leancodec.Writer, v sessions.Op) {
	w.String(string(v.Kind))
	w.String(string(v.Phase))
	w.Int64(v.Epoch)
	PutTarget(w, v.Target)
	w.Int64(v.Admission)
	w.Int64(int64(v.Effect))
	w.Int64(v.Attempts)
	w.Int64(int64(v.RetryAt))
	w.Int64(int64(v.DrainBy))
	w.Bool(v.Final)
	w.Bool(v.Frozen)
	w.Bool(v.Back)
	w.String(string(v.Then))
	w.String(v.Cause)
	leancodec.List(w, v.Manifest, PutSavedCopy)
	w.Bool(v.SaveTold)
	w.Bool(v.UnsavedTold)
}

func GetOp(r *leancodec.Reader) sessions.Op {
	return sessions.Op{
		Kind:        sessions.OpKind(r.String()),
		Phase:       sessions.OpPhase(r.String()),
		Epoch:       r.Int64(),
		Target:      GetTarget(r),
		Admission:   r.Int64(),
		Effect:      core.EffectID(r.Int64()),
		Attempts:    r.Int64(),
		RetryAt:     core.Time(r.Int64()),
		DrainBy:     core.Time(r.Int64()),
		Final:       r.Bool(),
		Frozen:      r.Bool(),
		Back:        r.Bool(),
		Then:        sessions.OpKind(r.String()),
		Cause:       r.String(),
		Manifest:    leancodec.ReadList(r, GetSavedCopy),
		SaveTold:    r.Bool(),
		UnsavedTold: r.Bool(),
	}
}

func MarkOp(p int64, v sessions.Op) sessions.Op {
	return sessions.Op{
		Kind:        sessions.OpKind(leancodec.MarkString(p+1, string(v.Kind))),
		Phase:       sessions.OpPhase(leancodec.MarkString(p+2, string(v.Phase))),
		Epoch:       leancodec.MarkInt64(p+3, v.Epoch),
		Target:      MarkTarget(p+4, v.Target),
		Admission:   leancodec.MarkInt64(p+5, v.Admission),
		Effect:      core.EffectID(leancodec.MarkInt64(p+6, int64(v.Effect))),
		Attempts:    leancodec.MarkInt64(p+7, v.Attempts),
		RetryAt:     core.Time(leancodec.MarkInt64(p+8, int64(v.RetryAt))),
		DrainBy:     core.Time(leancodec.MarkInt64(p+9, int64(v.DrainBy))),
		Final:       leancodec.MarkBool(p+10, v.Final),
		Frozen:      leancodec.MarkBool(p+11, v.Frozen),
		Back:        leancodec.MarkBool(p+12, v.Back),
		Then:        sessions.OpKind(leancodec.MarkString(p+13, string(v.Then))),
		Cause:       leancodec.MarkString(p+14, v.Cause),
		Manifest:    leancodec.MarkList(p+15, v.Manifest, MarkSavedCopy),
		SaveTold:    leancodec.MarkBool(p+16, v.SaveTold),
		UnsavedTold: leancodec.MarkBool(p+17, v.UnsavedTold),
	}
}

func PutIssue(w *leancodec.Writer, v sessions.Issue) {
	w.String(v.Key)
	w.String(string(v.Status))
	w.Int64(v.Admission)
	w.Int64(v.Rank)
	leancodec.List(w, v.Owners, (*leancodec.Writer).String)
	w.String(v.Pod)
	w.String(v.PodUID)
	w.String(v.Volume)
	leancodec.List(w, v.Drift, (*leancodec.Writer).String)
	w.String(v.ReplaceAsked)
	w.Int64(v.Epoch)
	PutOp(w, v.Op)
}

func GetIssue(r *leancodec.Reader) sessions.Issue {
	return sessions.Issue{
		Key:          r.String(),
		Status:       sessions.Status(r.String()),
		Admission:    r.Int64(),
		Rank:         r.Int64(),
		Owners:       leancodec.ReadList(r, (*leancodec.Reader).String),
		Pod:          r.String(),
		PodUID:       r.String(),
		Volume:       r.String(),
		Drift:        leancodec.ReadList(r, (*leancodec.Reader).String),
		ReplaceAsked: r.String(),
		Epoch:        r.Int64(),
		Op:           GetOp(r),
	}
}

func MarkIssue(p int64, v sessions.Issue) sessions.Issue {
	return sessions.Issue{
		Key:          leancodec.MarkString(p+1, v.Key),
		Status:       sessions.Status(leancodec.MarkString(p+2, string(v.Status))),
		Admission:    leancodec.MarkInt64(p+3, v.Admission),
		Rank:         leancodec.MarkInt64(p+4, v.Rank),
		Owners:       leancodec.MarkList(p+5, v.Owners, leancodec.MarkString),
		Pod:          leancodec.MarkString(p+6, v.Pod),
		PodUID:       leancodec.MarkString(p+7, v.PodUID),
		Volume:       leancodec.MarkString(p+8, v.Volume),
		Drift:        leancodec.MarkList(p+9, v.Drift, leancodec.MarkString),
		ReplaceAsked: leancodec.MarkString(p+10, v.ReplaceAsked),
		Epoch:        leancodec.MarkInt64(p+11, v.Epoch),
		Op:           MarkOp(p+12, v.Op),
	}
}

func PutWant(w *leancodec.Writer, v sessions.Want) {
	w.String(v.Reason)
	w.String(v.Ref)
	w.String(v.PlanAgent)
	w.String(v.Head)
}

func GetWant(r *leancodec.Reader) sessions.Want {
	return sessions.Want{
		Reason:    r.String(),
		Ref:       r.String(),
		PlanAgent: r.String(),
		Head:      r.String(),
	}
}

func MarkWant(p int64, v sessions.Want) sessions.Want {
	return sessions.Want{
		Reason:    leancodec.MarkString(p+1, v.Reason),
		Ref:       leancodec.MarkString(p+2, v.Ref),
		PlanAgent: leancodec.MarkString(p+3, v.PlanAgent),
		Head:      leancodec.MarkString(p+4, v.Head),
	}
}

func PutConversation(w *leancodec.Writer, v sessions.Conversation) {
	w.String(v.Session)
	w.String(v.File)
	w.String(v.PlanAgent)
	w.String(v.Profile)
	w.Int64(int64(v.Born))
}

func GetConversation(r *leancodec.Reader) sessions.Conversation {
	return sessions.Conversation{
		Session:   r.String(),
		File:      r.String(),
		PlanAgent: r.String(),
		Profile:   r.String(),
		Born:      core.Time(r.Int64()),
	}
}

func MarkConversation(p int64, v sessions.Conversation) sessions.Conversation {
	return sessions.Conversation{
		Session:   leancodec.MarkString(p+1, v.Session),
		File:      leancodec.MarkString(p+2, v.File),
		PlanAgent: leancodec.MarkString(p+3, v.PlanAgent),
		Profile:   leancodec.MarkString(p+4, v.Profile),
		Born:      core.Time(leancodec.MarkInt64(p+5, int64(v.Born))),
	}
}

func PutReplace(w *leancodec.Writer, v sessions.Replace) {
	w.String(v.When)
	w.String(v.Reason)
}

func GetReplace(r *leancodec.Reader) sessions.Replace {
	return sessions.Replace{
		When:   r.String(),
		Reason: r.String(),
	}
}

func MarkReplace(p int64, v sessions.Replace) sessions.Replace {
	return sessions.Replace{
		When:   leancodec.MarkString(p+1, v.When),
		Reason: leancodec.MarkString(p+2, v.Reason),
	}
}

func PutWork(w *leancodec.Writer, v sessions.Work) {
	w.Bool(v.Busy)
	w.Bool(v.Owes)
	w.Bool(v.Queued)
	w.Bool(v.Quiet)
}

func GetWork(r *leancodec.Reader) sessions.Work {
	return sessions.Work{
		Busy:   r.Bool(),
		Owes:   r.Bool(),
		Queued: r.Bool(),
		Quiet:  r.Bool(),
	}
}

func MarkWork(p int64, v sessions.Work) sessions.Work {
	return sessions.Work{
		Busy:   leancodec.MarkBool(p+1, v.Busy),
		Owes:   leancodec.MarkBool(p+2, v.Owes),
		Queued: leancodec.MarkBool(p+3, v.Queued),
		Quiet:  leancodec.MarkBool(p+4, v.Quiet),
	}
}

func PutFacts(w *leancodec.Writer, v sessions.Facts) {
	w.Int64(v.Launch)
	w.Bool(v.Ready)
	w.Bool(v.Sendable)
	w.Bool(v.Recipient)
	w.String(v.Blocked)
	w.Bool(v.Frozen)
	w.Bool(v.Controller)
	w.String(v.Owner)
	leancodec.List(w, v.Owners, (*leancodec.Writer).String)
	w.Bool(v.Waiting)
	w.String(v.Role)
}

func GetFacts(r *leancodec.Reader) sessions.Facts {
	return sessions.Facts{
		Launch:     r.Int64(),
		Ready:      r.Bool(),
		Sendable:   r.Bool(),
		Recipient:  r.Bool(),
		Blocked:    r.String(),
		Frozen:     r.Bool(),
		Controller: r.Bool(),
		Owner:      r.String(),
		Owners:     leancodec.ReadList(r, (*leancodec.Reader).String),
		Waiting:    r.Bool(),
		Role:       r.String(),
	}
}

func MarkFacts(p int64, v sessions.Facts) sessions.Facts {
	return sessions.Facts{
		Launch:     leancodec.MarkInt64(p+1, v.Launch),
		Ready:      leancodec.MarkBool(p+2, v.Ready),
		Sendable:   leancodec.MarkBool(p+3, v.Sendable),
		Recipient:  leancodec.MarkBool(p+4, v.Recipient),
		Blocked:    leancodec.MarkString(p+5, v.Blocked),
		Frozen:     leancodec.MarkBool(p+6, v.Frozen),
		Controller: leancodec.MarkBool(p+7, v.Controller),
		Owner:      leancodec.MarkString(p+8, v.Owner),
		Owners:     leancodec.MarkList(p+9, v.Owners, leancodec.MarkString),
		Waiting:    leancodec.MarkBool(p+10, v.Waiting),
		Role:       leancodec.MarkString(p+11, v.Role),
	}
}

func PutAgent(w *leancodec.Writer, v sessions.Agent) {
	w.String(v.Key)
	w.String(v.Issue)
	w.String(v.Role)
	w.String(v.Backend)
	w.String(v.Profile)
	w.Bool(v.NoPlugin)
	leancodec.List(w, v.Wants, PutWant)
	w.Bool(v.TaskStopped)
	w.String(string(v.Proc))
	w.Int64(v.Launch)
	w.String(v.Pod)
	w.Int64(int64(v.Effect))
	w.Int64(int64(v.Deadline))
	w.String(v.StopWhy)
	w.Int64(v.Line)
	w.Bool(v.Recover)
	w.Int64(int64(v.RetryAt))
	w.Int64(int64(v.OwedSince))
	leancodec.List(w, v.Failures, func(w *leancodec.Writer, x core.Time) { w.Int64(int64(x)) })
	w.Int64(v.Deaths)
	w.String(v.Failure)
	w.String(v.FailureText)
	w.Int64(v.Retries)
	PutReplace(w, v.Replace)
	PutConversation(w, v.Conversation)
	PutConversation(w, v.Abandoned)
	w.String(v.AbandonedWhy)
	w.Bool(v.Fresh)
	w.String(v.FreshWhy)
	w.String(v.Mode)
	w.Bool(v.LookupUnavailable)
	w.Int64(v.ByAgentLaunch)
	w.Bool(v.InPlaceOfResume)
	w.Int64(v.Plugin)
	w.String(v.LaunchHead)
	w.Int64(v.Ends)
	PutWork(w, v.Work)
	PutFacts(w, v.Told)
}

func GetAgent(r *leancodec.Reader) sessions.Agent {
	return sessions.Agent{
		Key:               r.String(),
		Issue:             r.String(),
		Role:              r.String(),
		Backend:           r.String(),
		Profile:           r.String(),
		NoPlugin:          r.Bool(),
		Wants:             leancodec.ReadList(r, GetWant),
		TaskStopped:       r.Bool(),
		Proc:              sessions.Proc(r.String()),
		Launch:            r.Int64(),
		Pod:               r.String(),
		Effect:            core.EffectID(r.Int64()),
		Deadline:          core.Time(r.Int64()),
		StopWhy:           r.String(),
		Line:              r.Int64(),
		Recover:           r.Bool(),
		RetryAt:           core.Time(r.Int64()),
		OwedSince:         core.Time(r.Int64()),
		Failures:          leancodec.ReadList(r, func(r *leancodec.Reader) core.Time { return core.Time(r.Int64()) }),
		Deaths:            r.Int64(),
		Failure:           r.String(),
		FailureText:       r.String(),
		Retries:           r.Int64(),
		Replace:           GetReplace(r),
		Conversation:      GetConversation(r),
		Abandoned:         GetConversation(r),
		AbandonedWhy:      r.String(),
		Fresh:             r.Bool(),
		FreshWhy:          r.String(),
		Mode:              r.String(),
		LookupUnavailable: r.Bool(),
		ByAgentLaunch:     r.Int64(),
		InPlaceOfResume:   r.Bool(),
		Plugin:            r.Int64(),
		LaunchHead:        r.String(),
		Ends:              r.Int64(),
		Work:              GetWork(r),
		Told:              GetFacts(r),
	}
}

func MarkAgent(p int64, v sessions.Agent) sessions.Agent {
	return sessions.Agent{
		Key:               leancodec.MarkString(p+1, v.Key),
		Issue:             leancodec.MarkString(p+2, v.Issue),
		Role:              leancodec.MarkString(p+3, v.Role),
		Backend:           leancodec.MarkString(p+4, v.Backend),
		Profile:           leancodec.MarkString(p+5, v.Profile),
		NoPlugin:          leancodec.MarkBool(p+6, v.NoPlugin),
		Wants:             leancodec.MarkList(p+7, v.Wants, MarkWant),
		TaskStopped:       leancodec.MarkBool(p+8, v.TaskStopped),
		Proc:              sessions.Proc(leancodec.MarkString(p+9, string(v.Proc))),
		Launch:            leancodec.MarkInt64(p+10, v.Launch),
		Pod:               leancodec.MarkString(p+11, v.Pod),
		Effect:            core.EffectID(leancodec.MarkInt64(p+12, int64(v.Effect))),
		Deadline:          core.Time(leancodec.MarkInt64(p+13, int64(v.Deadline))),
		StopWhy:           leancodec.MarkString(p+14, v.StopWhy),
		Line:              leancodec.MarkInt64(p+15, v.Line),
		Recover:           leancodec.MarkBool(p+16, v.Recover),
		RetryAt:           core.Time(leancodec.MarkInt64(p+17, int64(v.RetryAt))),
		OwedSince:         core.Time(leancodec.MarkInt64(p+18, int64(v.OwedSince))),
		Failures:          leancodec.MarkList(p+19, v.Failures, func(p int64, x core.Time) core.Time { return core.Time(leancodec.MarkInt64(p, int64(x))) }),
		Deaths:            leancodec.MarkInt64(p+20, v.Deaths),
		Failure:           leancodec.MarkString(p+21, v.Failure),
		FailureText:       leancodec.MarkString(p+22, v.FailureText),
		Retries:           leancodec.MarkInt64(p+23, v.Retries),
		Replace:           MarkReplace(p+24, v.Replace),
		Conversation:      MarkConversation(p+25, v.Conversation),
		Abandoned:         MarkConversation(p+26, v.Abandoned),
		AbandonedWhy:      leancodec.MarkString(p+27, v.AbandonedWhy),
		Fresh:             leancodec.MarkBool(p+28, v.Fresh),
		FreshWhy:          leancodec.MarkString(p+29, v.FreshWhy),
		Mode:              leancodec.MarkString(p+30, v.Mode),
		LookupUnavailable: leancodec.MarkBool(p+31, v.LookupUnavailable),
		ByAgentLaunch:     leancodec.MarkInt64(p+32, v.ByAgentLaunch),
		InPlaceOfResume:   leancodec.MarkBool(p+33, v.InPlaceOfResume),
		Plugin:            leancodec.MarkInt64(p+34, v.Plugin),
		LaunchHead:        leancodec.MarkString(p+35, v.LaunchHead),
		Ends:              leancodec.MarkInt64(p+36, v.Ends),
		Work:              MarkWork(p+37, v.Work),
		Told:              MarkFacts(p+38, v.Told),
	}
}

func PutPodHold(w *leancodec.Writer, v sessions.PodHold) {
	w.String(v.Pod)
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.Phase)
	w.Int64(int64(v.Until))
}

func GetPodHold(r *leancodec.Reader) sessions.PodHold {
	return sessions.PodHold{
		Pod:    r.String(),
		Agent:  r.String(),
		Launch: r.Int64(),
		Phase:  r.String(),
		Until:  core.Time(r.Int64()),
	}
}

func MarkPodHold(p int64, v sessions.PodHold) sessions.PodHold {
	return sessions.PodHold{
		Pod:    leancodec.MarkString(p+1, v.Pod),
		Agent:  leancodec.MarkString(p+2, v.Agent),
		Launch: leancodec.MarkInt64(p+3, v.Launch),
		Phase:  leancodec.MarkString(p+4, v.Phase),
		Until:  core.Time(leancodec.MarkInt64(p+5, int64(v.Until))),
	}
}

func PutWait(w *leancodec.Writer, v sessions.Wait) {
	w.String(v.ID)
	w.String(v.Agent)
	w.String(v.Run)
	w.Int64(int64(v.Until))
	w.Bool(v.Due)
	w.Int64(v.Episode)
}

func GetWait(r *leancodec.Reader) sessions.Wait {
	return sessions.Wait{
		ID:      r.String(),
		Agent:   r.String(),
		Run:     r.String(),
		Until:   core.Time(r.Int64()),
		Due:     r.Bool(),
		Episode: r.Int64(),
	}
}

func MarkWait(p int64, v sessions.Wait) sessions.Wait {
	return sessions.Wait{
		ID:      leancodec.MarkString(p+1, v.ID),
		Agent:   leancodec.MarkString(p+2, v.Agent),
		Run:     leancodec.MarkString(p+3, v.Run),
		Until:   core.Time(leancodec.MarkInt64(p+4, int64(v.Until))),
		Due:     leancodec.MarkBool(p+5, v.Due),
		Episode: leancodec.MarkInt64(p+6, v.Episode),
	}
}

func PutPending(w *leancodec.Writer, v sessions.Pending) {
	w.Int64(int64(v.ID))
	w.String(string(v.Kind))
	w.Bool(v.Begun)
	w.Bool(v.Cancel)
}

func GetPending(r *leancodec.Reader) sessions.Pending {
	return sessions.Pending{
		ID:     core.EffectID(r.Int64()),
		Kind:   sessions.EffectKind(r.String()),
		Begun:  r.Bool(),
		Cancel: r.Bool(),
	}
}

func MarkPending(p int64, v sessions.Pending) sessions.Pending {
	return sessions.Pending{
		ID:     core.EffectID(leancodec.MarkInt64(p+1, int64(v.ID))),
		Kind:   sessions.EffectKind(leancodec.MarkString(p+2, string(v.Kind))),
		Begun:  leancodec.MarkBool(p+3, v.Begun),
		Cancel: leancodec.MarkBool(p+4, v.Cancel),
	}
}

func PutState(w *leancodec.Writer, v sessions.State) {
	w.Int64(int64(v.Now))
	w.Int64(int64(v.Alarm))
	w.Int64(int64(v.LastEffect))
	w.Int64(v.LastSeq)
	w.Int64(v.LastEpisode)
	w.Bool(v.Paused)
	leancodec.List(w, v.Issues, PutIssue)
	leancodec.List(w, v.Agents, PutAgent)
	leancodec.List(w, v.Holds, PutPodHold)
	leancodec.List(w, v.Waits, PutWait)
	w.Int64(int64(v.RateTAT))
	w.Int64(int64(v.ReplaceTAT))
	leancodec.List(w, v.Pending, PutPending)
}

func GetState(r *leancodec.Reader) sessions.State {
	return sessions.State{
		Now:         core.Time(r.Int64()),
		Alarm:       core.Time(r.Int64()),
		LastEffect:  core.EffectID(r.Int64()),
		LastSeq:     r.Int64(),
		LastEpisode: r.Int64(),
		Paused:      r.Bool(),
		Issues:      leancodec.ReadList(r, GetIssue),
		Agents:      leancodec.ReadList(r, GetAgent),
		Holds:       leancodec.ReadList(r, GetPodHold),
		Waits:       leancodec.ReadList(r, GetWait),
		RateTAT:     core.Time(r.Int64()),
		ReplaceTAT:  core.Time(r.Int64()),
		Pending:     leancodec.ReadList(r, GetPending),
	}
}

func MarkState(p int64, v sessions.State) sessions.State {
	return sessions.State{
		Now:         core.Time(leancodec.MarkInt64(p+1, int64(v.Now))),
		Alarm:       core.Time(leancodec.MarkInt64(p+2, int64(v.Alarm))),
		LastEffect:  core.EffectID(leancodec.MarkInt64(p+3, int64(v.LastEffect))),
		LastSeq:     leancodec.MarkInt64(p+4, v.LastSeq),
		LastEpisode: leancodec.MarkInt64(p+5, v.LastEpisode),
		Paused:      leancodec.MarkBool(p+6, v.Paused),
		Issues:      leancodec.MarkList(p+7, v.Issues, MarkIssue),
		Agents:      leancodec.MarkList(p+8, v.Agents, MarkAgent),
		Holds:       leancodec.MarkList(p+9, v.Holds, MarkPodHold),
		Waits:       leancodec.MarkList(p+10, v.Waits, MarkWait),
		RateTAT:     core.Time(leancodec.MarkInt64(p+11, int64(v.RateTAT))),
		ReplaceTAT:  core.Time(leancodec.MarkInt64(p+12, int64(v.ReplaceTAT))),
		Pending:     leancodec.MarkList(p+13, v.Pending, MarkPending),
	}
}

func PutLimits(w *leancodec.Writer, v sessions.Limits) {
	w.Int64(int64(v.RegisterBound))
	w.Int64(int64(v.ReadyBound))
	w.Int64(int64(v.StopBound))
	w.Int64(int64(v.StopRetry))
	w.Int64(int64(v.ProbeInterval))
	w.Int64(v.LaunchFailureLimit)
	w.Int64(int64(v.LaunchWindow))
	w.Int64(int64(v.LaunchBackoff))
	w.Int64(v.LaunchBackoffDoublings)
	w.Int64(int64(v.LaunchBackoffMax))
	w.Int64(int64(v.ControllerRetryFirst))
	w.Int64(int64(v.ControllerRetryMax))
	w.Int64(int64(v.ControllerSessionMaxAge))
	w.Int64(v.ControllerSessionEnds)
	w.Int64(v.PluginFloor)
	w.Int64(int64(v.PodLoadBound))
	w.Int64(int64(v.PodLoadSettle))
	w.Int64(v.RatePerMinute)
	w.Int64(v.RateBurst)
	w.Int64(int64(v.RateExemptAfter))
	w.Int64(int64(v.DrainBound))
	w.Int64(int64(v.OpRetryFirst))
	w.Int64(int64(v.OpRetryMax))
	w.Int64(v.ReplaceMaxOpen)
	w.Int64(v.ReplacePerMinute)
	leancodec.List(w, v.BreakingDrift, (*leancodec.Writer).String)
	leancodec.List(w, v.StartWaitDrift, (*leancodec.Writer).String)
}

func GetLimits(r *leancodec.Reader) sessions.Limits {
	return sessions.Limits{
		RegisterBound:           core.Time(r.Int64()),
		ReadyBound:              core.Time(r.Int64()),
		StopBound:               core.Time(r.Int64()),
		StopRetry:               core.Time(r.Int64()),
		ProbeInterval:           core.Time(r.Int64()),
		LaunchFailureLimit:      r.Int64(),
		LaunchWindow:            core.Time(r.Int64()),
		LaunchBackoff:           core.Time(r.Int64()),
		LaunchBackoffDoublings:  r.Int64(),
		LaunchBackoffMax:        core.Time(r.Int64()),
		ControllerRetryFirst:    core.Time(r.Int64()),
		ControllerRetryMax:      core.Time(r.Int64()),
		ControllerSessionMaxAge: core.Time(r.Int64()),
		ControllerSessionEnds:   r.Int64(),
		PluginFloor:             r.Int64(),
		PodLoadBound:            core.Time(r.Int64()),
		PodLoadSettle:           core.Time(r.Int64()),
		RatePerMinute:           r.Int64(),
		RateBurst:               r.Int64(),
		RateExemptAfter:         core.Time(r.Int64()),
		DrainBound:              core.Time(r.Int64()),
		OpRetryFirst:            core.Time(r.Int64()),
		OpRetryMax:              core.Time(r.Int64()),
		ReplaceMaxOpen:          r.Int64(),
		ReplacePerMinute:        r.Int64(),
		BreakingDrift:           leancodec.ReadList(r, (*leancodec.Reader).String),
		StartWaitDrift:          leancodec.ReadList(r, (*leancodec.Reader).String),
	}
}

func MarkLimits(p int64, v sessions.Limits) sessions.Limits {
	return sessions.Limits{
		RegisterBound:           core.Time(leancodec.MarkInt64(p+1, int64(v.RegisterBound))),
		ReadyBound:              core.Time(leancodec.MarkInt64(p+2, int64(v.ReadyBound))),
		StopBound:               core.Time(leancodec.MarkInt64(p+3, int64(v.StopBound))),
		StopRetry:               core.Time(leancodec.MarkInt64(p+4, int64(v.StopRetry))),
		ProbeInterval:           core.Time(leancodec.MarkInt64(p+5, int64(v.ProbeInterval))),
		LaunchFailureLimit:      leancodec.MarkInt64(p+6, v.LaunchFailureLimit),
		LaunchWindow:            core.Time(leancodec.MarkInt64(p+7, int64(v.LaunchWindow))),
		LaunchBackoff:           core.Time(leancodec.MarkInt64(p+8, int64(v.LaunchBackoff))),
		LaunchBackoffDoublings:  leancodec.MarkInt64(p+9, v.LaunchBackoffDoublings),
		LaunchBackoffMax:        core.Time(leancodec.MarkInt64(p+10, int64(v.LaunchBackoffMax))),
		ControllerRetryFirst:    core.Time(leancodec.MarkInt64(p+11, int64(v.ControllerRetryFirst))),
		ControllerRetryMax:      core.Time(leancodec.MarkInt64(p+12, int64(v.ControllerRetryMax))),
		ControllerSessionMaxAge: core.Time(leancodec.MarkInt64(p+13, int64(v.ControllerSessionMaxAge))),
		ControllerSessionEnds:   leancodec.MarkInt64(p+14, v.ControllerSessionEnds),
		PluginFloor:             leancodec.MarkInt64(p+15, v.PluginFloor),
		PodLoadBound:            core.Time(leancodec.MarkInt64(p+16, int64(v.PodLoadBound))),
		PodLoadSettle:           core.Time(leancodec.MarkInt64(p+17, int64(v.PodLoadSettle))),
		RatePerMinute:           leancodec.MarkInt64(p+18, v.RatePerMinute),
		RateBurst:               leancodec.MarkInt64(p+19, v.RateBurst),
		RateExemptAfter:         core.Time(leancodec.MarkInt64(p+20, int64(v.RateExemptAfter))),
		DrainBound:              core.Time(leancodec.MarkInt64(p+21, int64(v.DrainBound))),
		OpRetryFirst:            core.Time(leancodec.MarkInt64(p+22, int64(v.OpRetryFirst))),
		OpRetryMax:              core.Time(leancodec.MarkInt64(p+23, int64(v.OpRetryMax))),
		ReplaceMaxOpen:          leancodec.MarkInt64(p+24, v.ReplaceMaxOpen),
		ReplacePerMinute:        leancodec.MarkInt64(p+25, v.ReplacePerMinute),
		BreakingDrift:           leancodec.MarkList(p+26, v.BreakingDrift, leancodec.MarkString),
		StartWaitDrift:          leancodec.MarkList(p+27, v.StartWaitDrift, leancodec.MarkString),
	}
}

func PutDesired(w *leancodec.Writer, v sessions.Desired) {
	w.String(v.Agent)
	w.String(v.Issue)
	w.String(v.Role)
	w.String(v.Backend)
	w.String(v.Profile)
	w.Bool(v.NoPlugin)
	leancodec.List(w, v.Wants, PutWant)
	w.Bool(v.TaskStopped)
	PutConversation(w, v.Kept)
}

func GetDesired(r *leancodec.Reader) sessions.Desired {
	return sessions.Desired{
		Agent:       r.String(),
		Issue:       r.String(),
		Role:        r.String(),
		Backend:     r.String(),
		Profile:     r.String(),
		NoPlugin:    r.Bool(),
		Wants:       leancodec.ReadList(r, GetWant),
		TaskStopped: r.Bool(),
		Kept:        GetConversation(r),
	}
}

func MarkDesired(p int64, v sessions.Desired) sessions.Desired {
	return sessions.Desired{
		Agent:       leancodec.MarkString(p+1, v.Agent),
		Issue:       leancodec.MarkString(p+2, v.Issue),
		Role:        leancodec.MarkString(p+3, v.Role),
		Backend:     leancodec.MarkString(p+4, v.Backend),
		Profile:     leancodec.MarkString(p+5, v.Profile),
		NoPlugin:    leancodec.MarkBool(p+6, v.NoPlugin),
		Wants:       leancodec.MarkList(p+7, v.Wants, MarkWant),
		TaskStopped: leancodec.MarkBool(p+8, v.TaskStopped),
		Kept:        MarkConversation(p+9, v.Kept),
	}
}

func PutIssueFacts(w *leancodec.Writer, v sessions.IssueFacts) {
	w.String(v.Issue)
	w.String(string(v.Status))
	w.Int64(v.Rank)
	leancodec.List(w, v.Owners, (*leancodec.Writer).String)
	w.String(v.Pod)
}

func GetIssueFacts(r *leancodec.Reader) sessions.IssueFacts {
	return sessions.IssueFacts{
		Issue:  r.String(),
		Status: sessions.Status(r.String()),
		Rank:   r.Int64(),
		Owners: leancodec.ReadList(r, (*leancodec.Reader).String),
		Pod:    r.String(),
	}
}

func MarkIssueFacts(p int64, v sessions.IssueFacts) sessions.IssueFacts {
	return sessions.IssueFacts{
		Issue:  leancodec.MarkString(p+1, v.Issue),
		Status: sessions.Status(leancodec.MarkString(p+2, string(v.Status))),
		Rank:   leancodec.MarkInt64(p+3, v.Rank),
		Owners: leancodec.MarkList(p+4, v.Owners, leancodec.MarkString),
		Pod:    leancodec.MarkString(p+5, v.Pod),
	}
}

func PutAdmitted(w *leancodec.Writer, v sessions.Admitted) {
	w.String(v.Issue)
	w.Int64(v.Admission)
}

func GetAdmitted(r *leancodec.Reader) sessions.Admitted {
	return sessions.Admitted{
		Issue:     r.String(),
		Admission: r.Int64(),
	}
}

func MarkAdmitted(p int64, v sessions.Admitted) sessions.Admitted {
	return sessions.Admitted{
		Issue:     leancodec.MarkString(p+1, v.Issue),
		Admission: leancodec.MarkInt64(p+2, v.Admission),
	}
}

func PutReplacePod(w *leancodec.Writer, v sessions.ReplacePod) {
	w.String(v.Issue)
	w.String(v.Reason)
}

func GetReplacePod(r *leancodec.Reader) sessions.ReplacePod {
	return sessions.ReplacePod{
		Issue:  r.String(),
		Reason: r.String(),
	}
}

func MarkReplacePod(p int64, v sessions.ReplacePod) sessions.ReplacePod {
	return sessions.ReplacePod{
		Issue:  leancodec.MarkString(p+1, v.Issue),
		Reason: leancodec.MarkString(p+2, v.Reason),
	}
}

func PutDrift(w *leancodec.Writer, v sessions.Drift) {
	w.String(v.Issue)
	w.String(v.PodUID)
	leancodec.List(w, v.Kinds, (*leancodec.Writer).String)
}

func GetDrift(r *leancodec.Reader) sessions.Drift {
	return sessions.Drift{
		Issue:  r.String(),
		PodUID: r.String(),
		Kinds:  leancodec.ReadList(r, (*leancodec.Reader).String),
	}
}

func MarkDrift(p int64, v sessions.Drift) sessions.Drift {
	return sessions.Drift{
		Issue:  leancodec.MarkString(p+1, v.Issue),
		PodUID: leancodec.MarkString(p+2, v.PodUID),
		Kinds:  leancodec.MarkList(p+3, v.Kinds, leancodec.MarkString),
	}
}

func PutPodSeen(w *leancodec.Writer, v sessions.PodSeen) {
	w.String(v.Issue)
	w.String(v.Pod)
	w.String(v.PodUID)
	w.String(v.Volume)
}

func GetPodSeen(r *leancodec.Reader) sessions.PodSeen {
	return sessions.PodSeen{
		Issue:  r.String(),
		Pod:    r.String(),
		PodUID: r.String(),
		Volume: r.String(),
	}
}

func MarkPodSeen(p int64, v sessions.PodSeen) sessions.PodSeen {
	return sessions.PodSeen{
		Issue:  leancodec.MarkString(p+1, v.Issue),
		Pod:    leancodec.MarkString(p+2, v.Pod),
		PodUID: leancodec.MarkString(p+3, v.PodUID),
		Volume: leancodec.MarkString(p+4, v.Volume),
	}
}

func PutNeed(w *leancodec.Writer, v sessions.Need) {
	w.String(v.Agent)
	w.String(v.Ref)
}

func GetNeed(r *leancodec.Reader) sessions.Need {
	return sessions.Need{
		Agent: r.String(),
		Ref:   r.String(),
	}
}

func MarkNeed(p int64, v sessions.Need) sessions.Need {
	return sessions.Need{
		Agent: leancodec.MarkString(p+1, v.Agent),
		Ref:   leancodec.MarkString(p+2, v.Ref),
	}
}

func PutRetry(w *leancodec.Writer, v sessions.Retry) {
	w.String(v.Agent)
	w.String(v.By)
	w.Bool(v.Fresh)
	w.Bool(v.Force)
}

func GetRetry(r *leancodec.Reader) sessions.Retry {
	return sessions.Retry{
		Agent: r.String(),
		By:    r.String(),
		Fresh: r.Bool(),
		Force: r.Bool(),
	}
}

func MarkRetry(p int64, v sessions.Retry) sessions.Retry {
	return sessions.Retry{
		Agent: leancodec.MarkString(p+1, v.Agent),
		By:    leancodec.MarkString(p+2, v.By),
		Fresh: leancodec.MarkBool(p+3, v.Fresh),
		Force: leancodec.MarkBool(p+4, v.Force),
	}
}

func PutWaitDeclared(w *leancodec.Writer, v sessions.WaitDeclared) {
	w.String(v.Wait)
	w.String(v.Agent)
	w.String(v.Run)
	w.Int64(int64(v.For))
}

func GetWaitDeclared(r *leancodec.Reader) sessions.WaitDeclared {
	return sessions.WaitDeclared{
		Wait:  r.String(),
		Agent: r.String(),
		Run:   r.String(),
		For:   core.Time(r.Int64()),
	}
}

func MarkWaitDeclared(p int64, v sessions.WaitDeclared) sessions.WaitDeclared {
	return sessions.WaitDeclared{
		Wait:  leancodec.MarkString(p+1, v.Wait),
		Agent: leancodec.MarkString(p+2, v.Agent),
		Run:   leancodec.MarkString(p+3, v.Run),
		For:   core.Time(leancodec.MarkInt64(p+4, int64(v.For))),
	}
}

func PutWaitEnded(w *leancodec.Writer, v sessions.WaitEnded) {
	w.String(v.Agent)
	w.String(v.Wait)
	w.String(v.Cause)
	w.String(v.Task)
}

func GetWaitEnded(r *leancodec.Reader) sessions.WaitEnded {
	return sessions.WaitEnded{
		Agent: r.String(),
		Wait:  r.String(),
		Cause: r.String(),
		Task:  r.String(),
	}
}

func MarkWaitEnded(p int64, v sessions.WaitEnded) sessions.WaitEnded {
	return sessions.WaitEnded{
		Agent: leancodec.MarkString(p+1, v.Agent),
		Wait:  leancodec.MarkString(p+2, v.Wait),
		Cause: leancodec.MarkString(p+3, v.Cause),
		Task:  leancodec.MarkString(p+4, v.Task),
	}
}

func PutAsked(w *leancodec.Writer, v sessions.Asked) {
	w.String(v.Agent)
	w.String(v.By)
}

func GetAsked(r *leancodec.Reader) sessions.Asked {
	return sessions.Asked{
		Agent: r.String(),
		By:    r.String(),
	}
}

func MarkAsked(p int64, v sessions.Asked) sessions.Asked {
	return sessions.Asked{
		Agent: leancodec.MarkString(p+1, v.Agent),
		By:    leancodec.MarkString(p+2, v.By),
	}
}

func PutEnded(w *leancodec.Writer, v sessions.Ended) {
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.Cause)
	w.Bool(v.OOM)
	w.Bool(v.Outside)
}

func GetEnded(r *leancodec.Reader) sessions.Ended {
	return sessions.Ended{
		Agent:   r.String(),
		Launch:  r.Int64(),
		Cause:   r.String(),
		OOM:     r.Bool(),
		Outside: r.Bool(),
	}
}

func MarkEnded(p int64, v sessions.Ended) sessions.Ended {
	return sessions.Ended{
		Agent:   leancodec.MarkString(p+1, v.Agent),
		Launch:  leancodec.MarkInt64(p+2, v.Launch),
		Cause:   leancodec.MarkString(p+3, v.Cause),
		OOM:     leancodec.MarkBool(p+4, v.OOM),
		Outside: leancodec.MarkBool(p+5, v.Outside),
	}
}

func PutPodEnded(w *leancodec.Writer, v sessions.PodEnded) {
	w.String(v.Pod)
	leancodec.List(w, v.Ended, PutEnded)
}

func GetPodEnded(r *leancodec.Reader) sessions.PodEnded {
	return sessions.PodEnded{
		Pod:   r.String(),
		Ended: leancodec.ReadList(r, GetEnded),
	}
}

func MarkPodEnded(p int64, v sessions.PodEnded) sessions.PodEnded {
	return sessions.PodEnded{
		Pod:   leancodec.MarkString(p+1, v.Pod),
		Ended: leancodec.MarkList(p+2, v.Ended, MarkEnded),
	}
}

func PutProcess(w *leancodec.Writer, v sessions.Process) {
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.Pod)
	w.String(v.PodUID)
}

func GetProcess(r *leancodec.Reader) sessions.Process {
	return sessions.Process{
		Agent:  r.String(),
		Launch: r.Int64(),
		Pod:    r.String(),
		PodUID: r.String(),
	}
}

func MarkProcess(p int64, v sessions.Process) sessions.Process {
	return sessions.Process{
		Agent:  leancodec.MarkString(p+1, v.Agent),
		Launch: leancodec.MarkInt64(p+2, v.Launch),
		Pod:    leancodec.MarkString(p+3, v.Pod),
		PodUID: leancodec.MarkString(p+4, v.PodUID),
	}
}

func PutInventory(w *leancodec.Writer, v sessions.Inventory) {
	w.Bool(v.Complete)
	leancodec.List(w, v.Live, PutProcess)
	leancodec.List(w, v.Gone, PutProcess)
}

func GetInventory(r *leancodec.Reader) sessions.Inventory {
	return sessions.Inventory{
		Complete: r.Bool(),
		Live:     leancodec.ReadList(r, GetProcess),
		Gone:     leancodec.ReadList(r, GetProcess),
	}
}

func MarkInventory(p int64, v sessions.Inventory) sessions.Inventory {
	return sessions.Inventory{
		Complete: leancodec.MarkBool(p+1, v.Complete),
		Live:     leancodec.MarkList(p+2, v.Live, MarkProcess),
		Gone:     leancodec.MarkList(p+3, v.Gone, MarkProcess),
	}
}

func PutStale(w *leancodec.Writer, v sessions.Stale) {
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.What)
}

func GetStale(r *leancodec.Reader) sessions.Stale {
	return sessions.Stale{
		Agent:  r.String(),
		Launch: r.Int64(),
		What:   r.String(),
	}
}

func MarkStale(p int64, v sessions.Stale) sessions.Stale {
	return sessions.Stale{
		Agent:  leancodec.MarkString(p+1, v.Agent),
		Launch: leancodec.MarkInt64(p+2, v.Launch),
		What:   leancodec.MarkString(p+3, v.What),
	}
}

func PutRegistered(w *leancodec.Writer, v sessions.Registered) {
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.Session)
	w.String(v.File)
	w.String(v.Profile)
	w.Int64(v.Plugin)
	w.Int64(int64(v.Born))
}

func GetRegistered(r *leancodec.Reader) sessions.Registered {
	return sessions.Registered{
		Agent:   r.String(),
		Launch:  r.Int64(),
		Session: r.String(),
		File:    r.String(),
		Profile: r.String(),
		Plugin:  r.Int64(),
		Born:    core.Time(r.Int64()),
	}
}

func MarkRegistered(p int64, v sessions.Registered) sessions.Registered {
	return sessions.Registered{
		Agent:   leancodec.MarkString(p+1, v.Agent),
		Launch:  leancodec.MarkInt64(p+2, v.Launch),
		Session: leancodec.MarkString(p+3, v.Session),
		File:    leancodec.MarkString(p+4, v.File),
		Profile: leancodec.MarkString(p+5, v.Profile),
		Plugin:  leancodec.MarkInt64(p+6, v.Plugin),
		Born:    core.Time(leancodec.MarkInt64(p+7, int64(v.Born))),
	}
}

func PutRegisterRefused(w *leancodec.Writer, v sessions.RegisterRefused) {
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.Cause)
}

func GetRegisterRefused(r *leancodec.Reader) sessions.RegisterRefused {
	return sessions.RegisterRefused{
		Agent:  r.String(),
		Launch: r.Int64(),
		Cause:  r.String(),
	}
}

func MarkRegisterRefused(p int64, v sessions.RegisterRefused) sessions.RegisterRefused {
	return sessions.RegisterRefused{
		Agent:  leancodec.MarkString(p+1, v.Agent),
		Launch: leancodec.MarkInt64(p+2, v.Launch),
		Cause:  leancodec.MarkString(p+3, v.Cause),
	}
}

func PutAgentLaunch(w *leancodec.Writer, v sessions.AgentLaunch) {
	w.String(v.Agent)
	w.Int64(v.Launch)
}

func GetAgentLaunch(r *leancodec.Reader) sessions.AgentLaunch {
	return sessions.AgentLaunch{
		Agent:  r.String(),
		Launch: r.Int64(),
	}
}

func MarkAgentLaunch(p int64, v sessions.AgentLaunch) sessions.AgentLaunch {
	return sessions.AgentLaunch{
		Agent:  leancodec.MarkString(p+1, v.Agent),
		Launch: leancodec.MarkInt64(p+2, v.Launch),
	}
}

func PutSpawned(w *leancodec.Writer, v sessions.Spawned) {
	w.Int64(int64(v.Effect))
	w.String(v.Pod)
	w.String(v.PodUID)
}

func GetSpawned(r *leancodec.Reader) sessions.Spawned {
	return sessions.Spawned{
		Effect: core.EffectID(r.Int64()),
		Pod:    r.String(),
		PodUID: r.String(),
	}
}

func MarkSpawned(p int64, v sessions.Spawned) sessions.Spawned {
	return sessions.Spawned{
		Effect: core.EffectID(leancodec.MarkInt64(p+1, int64(v.Effect))),
		Pod:    leancodec.MarkString(p+2, v.Pod),
		PodUID: leancodec.MarkString(p+3, v.PodUID),
	}
}

func PutStartRefused(w *leancodec.Writer, v sessions.StartRefused) {
	w.Int64(int64(v.Effect))
	w.String(v.Fact)
	w.String(v.Text)
}

func GetStartRefused(r *leancodec.Reader) sessions.StartRefused {
	return sessions.StartRefused{
		Effect: core.EffectID(r.Int64()),
		Fact:   r.String(),
		Text:   r.String(),
	}
}

func MarkStartRefused(p int64, v sessions.StartRefused) sessions.StartRefused {
	return sessions.StartRefused{
		Effect: core.EffectID(leancodec.MarkInt64(p+1, int64(v.Effect))),
		Fact:   leancodec.MarkString(p+2, v.Fact),
		Text:   leancodec.MarkString(p+3, v.Text),
	}
}

func PutStopped(w *leancodec.Writer, v sessions.Stopped) {
	w.Int64(int64(v.Effect))
	w.String(v.Outcome)
}

func GetStopped(r *leancodec.Reader) sessions.Stopped {
	return sessions.Stopped{
		Effect:  core.EffectID(r.Int64()),
		Outcome: r.String(),
	}
}

func MarkStopped(p int64, v sessions.Stopped) sessions.Stopped {
	return sessions.Stopped{
		Effect:  core.EffectID(leancodec.MarkInt64(p+1, int64(v.Effect))),
		Outcome: leancodec.MarkString(p+2, v.Outcome),
	}
}

func PutFrozen(w *leancodec.Writer, v sessions.Frozen) {
	w.Int64(int64(v.Effect))
	w.Bool(v.OK)
	w.String(v.Cause)
	w.Bool(v.Moved)
	PutTarget(w, v.Live)
}

func GetFrozen(r *leancodec.Reader) sessions.Frozen {
	return sessions.Frozen{
		Effect: core.EffectID(r.Int64()),
		OK:     r.Bool(),
		Cause:  r.String(),
		Moved:  r.Bool(),
		Live:   GetTarget(r),
	}
}

func MarkFrozen(p int64, v sessions.Frozen) sessions.Frozen {
	return sessions.Frozen{
		Effect: core.EffectID(leancodec.MarkInt64(p+1, int64(v.Effect))),
		OK:     leancodec.MarkBool(p+2, v.OK),
		Cause:  leancodec.MarkString(p+3, v.Cause),
		Moved:  leancodec.MarkBool(p+4, v.Moved),
		Live:   MarkTarget(p+5, v.Live),
	}
}

func PutThawed(w *leancodec.Writer, v sessions.Thawed) {
	w.Int64(int64(v.Effect))
	w.Bool(v.Moved)
	PutTarget(w, v.Live)
}

func GetThawed(r *leancodec.Reader) sessions.Thawed {
	return sessions.Thawed{
		Effect: core.EffectID(r.Int64()),
		Moved:  r.Bool(),
		Live:   GetTarget(r),
	}
}

func MarkThawed(p int64, v sessions.Thawed) sessions.Thawed {
	return sessions.Thawed{
		Effect: core.EffectID(leancodec.MarkInt64(p+1, int64(v.Effect))),
		Moved:  leancodec.MarkBool(p+2, v.Moved),
		Live:   MarkTarget(p+3, v.Live),
	}
}

func PutSaved(w *leancodec.Writer, v sessions.Saved) {
	w.Int64(int64(v.Effect))
	w.Bool(v.OK)
	w.String(v.Cause)
	leancodec.List(w, v.Manifest, PutSavedCopy)
	w.Bool(v.Moved)
	PutTarget(w, v.Live)
}

func GetSaved(r *leancodec.Reader) sessions.Saved {
	return sessions.Saved{
		Effect:   core.EffectID(r.Int64()),
		OK:       r.Bool(),
		Cause:    r.String(),
		Manifest: leancodec.ReadList(r, GetSavedCopy),
		Moved:    r.Bool(),
		Live:     GetTarget(r),
	}
}

func MarkSaved(p int64, v sessions.Saved) sessions.Saved {
	return sessions.Saved{
		Effect:   core.EffectID(leancodec.MarkInt64(p+1, int64(v.Effect))),
		OK:       leancodec.MarkBool(p+2, v.OK),
		Cause:    leancodec.MarkString(p+3, v.Cause),
		Manifest: leancodec.MarkList(p+4, v.Manifest, MarkSavedCopy),
		Moved:    leancodec.MarkBool(p+5, v.Moved),
		Live:     MarkTarget(p+6, v.Live),
	}
}

func PutReleased(w *leancodec.Writer, v sessions.Released) {
	w.Int64(int64(v.Effect))
	w.String(v.Outcome)
	w.String(v.Cause)
	PutTarget(w, v.Live)
}

func GetReleased(r *leancodec.Reader) sessions.Released {
	return sessions.Released{
		Effect:  core.EffectID(r.Int64()),
		Outcome: r.String(),
		Cause:   r.String(),
		Live:    GetTarget(r),
	}
}

func MarkReleased(p int64, v sessions.Released) sessions.Released {
	return sessions.Released{
		Effect:  core.EffectID(leancodec.MarkInt64(p+1, int64(v.Effect))),
		Outcome: leancodec.MarkString(p+2, v.Outcome),
		Cause:   leancodec.MarkString(p+3, v.Cause),
		Live:    MarkTarget(p+4, v.Live),
	}
}

func PutRestored(w *leancodec.Writer, v sessions.Restored) {
	w.Int64(int64(v.Effect))
	w.Bool(v.OK)
	w.String(v.Cause)
	w.String(v.Pod)
	w.String(v.PodUID)
	w.String(v.Volume)
}

func GetRestored(r *leancodec.Reader) sessions.Restored {
	return sessions.Restored{
		Effect: core.EffectID(r.Int64()),
		OK:     r.Bool(),
		Cause:  r.String(),
		Pod:    r.String(),
		PodUID: r.String(),
		Volume: r.String(),
	}
}

func MarkRestored(p int64, v sessions.Restored) sessions.Restored {
	return sessions.Restored{
		Effect: core.EffectID(leancodec.MarkInt64(p+1, int64(v.Effect))),
		OK:     leancodec.MarkBool(p+2, v.OK),
		Cause:  leancodec.MarkString(p+3, v.Cause),
		Pod:    leancodec.MarkString(p+4, v.Pod),
		PodUID: leancodec.MarkString(p+5, v.PodUID),
		Volume: leancodec.MarkString(p+6, v.Volume),
	}
}

func PutReplaceAsked(w *leancodec.Writer, v sessions.ReplaceAsked) {
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.When)
	w.String(v.Reason)
}

func GetReplaceAsked(r *leancodec.Reader) sessions.ReplaceAsked {
	return sessions.ReplaceAsked{
		Agent:  r.String(),
		Launch: r.Int64(),
		When:   r.String(),
		Reason: r.String(),
	}
}

func MarkReplaceAsked(p int64, v sessions.ReplaceAsked) sessions.ReplaceAsked {
	return sessions.ReplaceAsked{
		Agent:  leancodec.MarkString(p+1, v.Agent),
		Launch: leancodec.MarkInt64(p+2, v.Launch),
		When:   leancodec.MarkString(p+3, v.When),
		Reason: leancodec.MarkString(p+4, v.Reason),
	}
}

func PutFail(w *leancodec.Writer, v sessions.Fail) {
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.Cause)
}

func GetFail(r *leancodec.Reader) sessions.Fail {
	return sessions.Fail{
		Agent:  r.String(),
		Launch: r.Int64(),
		Cause:  r.String(),
	}
}

func MarkFail(p int64, v sessions.Fail) sessions.Fail {
	return sessions.Fail{
		Agent:  leancodec.MarkString(p+1, v.Agent),
		Launch: leancodec.MarkInt64(p+2, v.Launch),
		Cause:  leancodec.MarkString(p+3, v.Cause),
	}
}

func PutWorkPoint(w *leancodec.Writer, v sessions.WorkPoint) {
	w.String(v.Kind)
	w.String(v.Subject)
	w.Int64(v.Episode)
}

func GetWorkPoint(r *leancodec.Reader) sessions.WorkPoint {
	return sessions.WorkPoint{
		Kind:    r.String(),
		Subject: r.String(),
		Episode: r.Int64(),
	}
}

func MarkWorkPoint(p int64, v sessions.WorkPoint) sessions.WorkPoint {
	return sessions.WorkPoint{
		Kind:    leancodec.MarkString(p+1, v.Kind),
		Subject: leancodec.MarkString(p+2, v.Subject),
		Episode: leancodec.MarkInt64(p+3, v.Episode),
	}
}

func PutReleaseKept(w *leancodec.Writer, v sessions.ReleaseKept) {
	w.String(v.Issue)
	w.String(v.By)
}

func GetReleaseKept(r *leancodec.Reader) sessions.ReleaseKept {
	return sessions.ReleaseKept{
		Issue: r.String(),
		By:    r.String(),
	}
}

func MarkReleaseKept(p int64, v sessions.ReleaseKept) sessions.ReleaseKept {
	return sessions.ReleaseKept{
		Issue: leancodec.MarkString(p+1, v.Issue),
		By:    leancodec.MarkString(p+2, v.By),
	}
}

func PutEvent(w *leancodec.Writer, v sessions.Event) {
	w.String(string(v.Kind))
	w.Int64(int64(v.At))
	w.Int64(int64(v.Effect))
	w.String(v.Agent)
	PutDesired(w, v.Desired)
	PutIssueFacts(w, v.IssueFacts)
	PutAdmitted(w, v.Admitted)
	w.Bool(v.Paused)
	PutReplacePod(w, v.ReplacePod)
	PutDrift(w, v.Drift)
	PutPodSeen(w, v.PodSeen)
	PutNeed(w, v.Need)
	PutRetry(w, v.Retry)
	PutWaitDeclared(w, v.WaitDeclared)
	PutWaitEnded(w, v.WaitEnded)
	PutAsked(w, v.Asked)
	PutEnded(w, v.Ended)
	PutPodEnded(w, v.PodEnded)
	PutInventory(w, v.Inventory)
	PutStale(w, v.Stale)
	PutRegistered(w, v.Registered)
	PutRegisterRefused(w, v.RegisterRefused)
	PutAgentLaunch(w, v.Ready)
	PutSpawned(w, v.Spawned)
	PutStartRefused(w, v.StartRefused)
	PutStopped(w, v.Stopped)
	PutFrozen(w, v.Frozen)
	PutThawed(w, v.Thawed)
	PutSaved(w, v.Saved)
	PutReleased(w, v.Released)
	PutRestored(w, v.Restored)
	PutReplaceAsked(w, v.Replace)
	PutFail(w, v.Fail)
	PutWork(w, v.Work)
	PutWorkPoint(w, v.WorkPoint)
	PutReleaseKept(w, v.ReleaseKept)
}

func GetEvent(r *leancodec.Reader) sessions.Event {
	return sessions.Event{
		Kind:            sessions.EventKind(r.String()),
		At:              core.Time(r.Int64()),
		Effect:          core.EffectID(r.Int64()),
		Agent:           r.String(),
		Desired:         GetDesired(r),
		IssueFacts:      GetIssueFacts(r),
		Admitted:        GetAdmitted(r),
		Paused:          r.Bool(),
		ReplacePod:      GetReplacePod(r),
		Drift:           GetDrift(r),
		PodSeen:         GetPodSeen(r),
		Need:            GetNeed(r),
		Retry:           GetRetry(r),
		WaitDeclared:    GetWaitDeclared(r),
		WaitEnded:       GetWaitEnded(r),
		Asked:           GetAsked(r),
		Ended:           GetEnded(r),
		PodEnded:        GetPodEnded(r),
		Inventory:       GetInventory(r),
		Stale:           GetStale(r),
		Registered:      GetRegistered(r),
		RegisterRefused: GetRegisterRefused(r),
		Ready:           GetAgentLaunch(r),
		Spawned:         GetSpawned(r),
		StartRefused:    GetStartRefused(r),
		Stopped:         GetStopped(r),
		Frozen:          GetFrozen(r),
		Thawed:          GetThawed(r),
		Saved:           GetSaved(r),
		Released:        GetReleased(r),
		Restored:        GetRestored(r),
		Replace:         GetReplaceAsked(r),
		Fail:            GetFail(r),
		Work:            GetWork(r),
		WorkPoint:       GetWorkPoint(r),
		ReleaseKept:     GetReleaseKept(r),
	}
}

func MarkEvent(p int64, v sessions.Event) sessions.Event {
	return sessions.Event{
		Kind:            sessions.EventKind(leancodec.MarkString(p+1, string(v.Kind))),
		At:              core.Time(leancodec.MarkInt64(p+2, int64(v.At))),
		Effect:          core.EffectID(leancodec.MarkInt64(p+3, int64(v.Effect))),
		Agent:           leancodec.MarkString(p+4, v.Agent),
		Desired:         MarkDesired(p+5, v.Desired),
		IssueFacts:      MarkIssueFacts(p+6, v.IssueFacts),
		Admitted:        MarkAdmitted(p+7, v.Admitted),
		Paused:          leancodec.MarkBool(p+8, v.Paused),
		ReplacePod:      MarkReplacePod(p+9, v.ReplacePod),
		Drift:           MarkDrift(p+10, v.Drift),
		PodSeen:         MarkPodSeen(p+11, v.PodSeen),
		Need:            MarkNeed(p+12, v.Need),
		Retry:           MarkRetry(p+13, v.Retry),
		WaitDeclared:    MarkWaitDeclared(p+14, v.WaitDeclared),
		WaitEnded:       MarkWaitEnded(p+15, v.WaitEnded),
		Asked:           MarkAsked(p+16, v.Asked),
		Ended:           MarkEnded(p+17, v.Ended),
		PodEnded:        MarkPodEnded(p+18, v.PodEnded),
		Inventory:       MarkInventory(p+19, v.Inventory),
		Stale:           MarkStale(p+20, v.Stale),
		Registered:      MarkRegistered(p+21, v.Registered),
		RegisterRefused: MarkRegisterRefused(p+22, v.RegisterRefused),
		Ready:           MarkAgentLaunch(p+23, v.Ready),
		Spawned:         MarkSpawned(p+24, v.Spawned),
		StartRefused:    MarkStartRefused(p+25, v.StartRefused),
		Stopped:         MarkStopped(p+26, v.Stopped),
		Frozen:          MarkFrozen(p+27, v.Frozen),
		Thawed:          MarkThawed(p+28, v.Thawed),
		Saved:           MarkSaved(p+29, v.Saved),
		Released:        MarkReleased(p+30, v.Released),
		Restored:        MarkRestored(p+31, v.Restored),
		Replace:         MarkReplaceAsked(p+32, v.Replace),
		Fail:            MarkFail(p+33, v.Fail),
		Work:            MarkWork(p+34, v.Work),
		WorkPoint:       MarkWorkPoint(p+35, v.WorkPoint),
		ReleaseKept:     MarkReleaseKept(p+36, v.ReleaseKept),
	}
}

func PutStartSession(w *leancodec.Writer, v sessions.StartSession) {
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.Issue)
	w.String(v.Role)
	w.String(v.Pod)
	w.String(v.Mode)
	PutConversation(w, v.Resume)
	w.String(v.FreshWhy)
	w.Bool(v.InPlaceOfResume)
	w.String(v.Head)
}

func GetStartSession(r *leancodec.Reader) sessions.StartSession {
	return sessions.StartSession{
		Agent:           r.String(),
		Launch:          r.Int64(),
		Issue:           r.String(),
		Role:            r.String(),
		Pod:             r.String(),
		Mode:            r.String(),
		Resume:          GetConversation(r),
		FreshWhy:        r.String(),
		InPlaceOfResume: r.Bool(),
		Head:            r.String(),
	}
}

func MarkStartSession(p int64, v sessions.StartSession) sessions.StartSession {
	return sessions.StartSession{
		Agent:           leancodec.MarkString(p+1, v.Agent),
		Launch:          leancodec.MarkInt64(p+2, v.Launch),
		Issue:           leancodec.MarkString(p+3, v.Issue),
		Role:            leancodec.MarkString(p+4, v.Role),
		Pod:             leancodec.MarkString(p+5, v.Pod),
		Mode:            leancodec.MarkString(p+6, v.Mode),
		Resume:          MarkConversation(p+7, v.Resume),
		FreshWhy:        leancodec.MarkString(p+8, v.FreshWhy),
		InPlaceOfResume: leancodec.MarkBool(p+9, v.InPlaceOfResume),
		Head:            leancodec.MarkString(p+10, v.Head),
	}
}

func PutStopSession(w *leancodec.Writer, v sessions.StopSession) {
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.Why)
	w.Bool(v.Release)
}

func GetStopSession(r *leancodec.Reader) sessions.StopSession {
	return sessions.StopSession{
		Agent:   r.String(),
		Launch:  r.Int64(),
		Why:     r.String(),
		Release: r.Bool(),
	}
}

func MarkStopSession(p int64, v sessions.StopSession) sessions.StopSession {
	return sessions.StopSession{
		Agent:   leancodec.MarkString(p+1, v.Agent),
		Launch:  leancodec.MarkInt64(p+2, v.Launch),
		Why:     leancodec.MarkString(p+3, v.Why),
		Release: leancodec.MarkBool(p+4, v.Release),
	}
}

func PutPodWork(w *leancodec.Writer, v sessions.PodWork) {
	w.String(v.Issue)
	w.Int64(v.Epoch)
	PutTarget(w, v.Target)
	w.Bool(v.Final)
}

func GetPodWork(r *leancodec.Reader) sessions.PodWork {
	return sessions.PodWork{
		Issue:  r.String(),
		Epoch:  r.Int64(),
		Target: GetTarget(r),
		Final:  r.Bool(),
	}
}

func MarkPodWork(p int64, v sessions.PodWork) sessions.PodWork {
	return sessions.PodWork{
		Issue:  leancodec.MarkString(p+1, v.Issue),
		Epoch:  leancodec.MarkInt64(p+2, v.Epoch),
		Target: MarkTarget(p+3, v.Target),
		Final:  leancodec.MarkBool(p+4, v.Final),
	}
}

func PutSavedWork(w *leancodec.Writer, v sessions.SavedWork) {
	w.String(v.Issue)
	w.Int64(v.Epoch)
	leancodec.List(w, v.Manifest, PutSavedCopy)
}

func GetSavedWork(r *leancodec.Reader) sessions.SavedWork {
	return sessions.SavedWork{
		Issue:    r.String(),
		Epoch:    r.Int64(),
		Manifest: leancodec.ReadList(r, GetSavedCopy),
	}
}

func MarkSavedWork(p int64, v sessions.SavedWork) sessions.SavedWork {
	return sessions.SavedWork{
		Issue:    leancodec.MarkString(p+1, v.Issue),
		Epoch:    leancodec.MarkInt64(p+2, v.Epoch),
		Manifest: leancodec.MarkList(p+3, v.Manifest, MarkSavedCopy),
	}
}

func PutUp(w *leancodec.Writer, v sessions.Up) {
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.Abandoned)
}

func GetUp(r *leancodec.Reader) sessions.Up {
	return sessions.Up{
		Agent:     r.String(),
		Launch:    r.Int64(),
		Abandoned: r.String(),
	}
}

func MarkUp(p int64, v sessions.Up) sessions.Up {
	return sessions.Up{
		Agent:     leancodec.MarkString(p+1, v.Agent),
		Launch:    leancodec.MarkInt64(p+2, v.Launch),
		Abandoned: leancodec.MarkString(p+3, v.Abandoned),
	}
}

func PutDown(w *leancodec.Writer, v sessions.Down) {
	w.String(v.Agent)
	w.Int64(v.Launch)
	w.String(v.Cause)
	w.Bool(v.OOM)
	w.Bool(v.Cut)
}

func GetDown(r *leancodec.Reader) sessions.Down {
	return sessions.Down{
		Agent:  r.String(),
		Launch: r.Int64(),
		Cause:  r.String(),
		OOM:    r.Bool(),
		Cut:    r.Bool(),
	}
}

func MarkDown(p int64, v sessions.Down) sessions.Down {
	return sessions.Down{
		Agent:  leancodec.MarkString(p+1, v.Agent),
		Launch: leancodec.MarkInt64(p+2, v.Launch),
		Cause:  leancodec.MarkString(p+3, v.Cause),
		OOM:    leancodec.MarkBool(p+4, v.OOM),
		Cut:    leancodec.MarkBool(p+5, v.Cut),
	}
}

func PutAgentFacts(w *leancodec.Writer, v sessions.AgentFacts) {
	w.String(v.Agent)
	PutFacts(w, v.Facts)
}

func GetAgentFacts(r *leancodec.Reader) sessions.AgentFacts {
	return sessions.AgentFacts{
		Agent: r.String(),
		Facts: GetFacts(r),
	}
}

func MarkAgentFacts(p int64, v sessions.AgentFacts) sessions.AgentFacts {
	return sessions.AgentFacts{
		Agent: leancodec.MarkString(p+1, v.Agent),
		Facts: MarkFacts(p+2, v.Facts),
	}
}

func PutTell(w *leancodec.Writer, v sessions.Tell) {
	w.String(v.Notice)
	w.String(v.To)
	w.String(v.Issue)
	w.String(v.Cause)
}

func GetTell(r *leancodec.Reader) sessions.Tell {
	return sessions.Tell{
		Notice: r.String(),
		To:     r.String(),
		Issue:  r.String(),
		Cause:  r.String(),
	}
}

func MarkTell(p int64, v sessions.Tell) sessions.Tell {
	return sessions.Tell{
		Notice: leancodec.MarkString(p+1, v.Notice),
		To:     leancodec.MarkString(p+2, v.To),
		Issue:  leancodec.MarkString(p+3, v.Issue),
		Cause:  leancodec.MarkString(p+4, v.Cause),
	}
}

func PutWake(w *leancodec.Writer, v sessions.Wake) {
	w.String(v.Task)
	w.String(v.Agent)
	w.String(v.Run)
	w.String(v.Wait)
}

func GetWake(r *leancodec.Reader) sessions.Wake {
	return sessions.Wake{
		Task:  r.String(),
		Agent: r.String(),
		Run:   r.String(),
		Wait:  r.String(),
	}
}

func MarkWake(p int64, v sessions.Wake) sessions.Wake {
	return sessions.Wake{
		Task:  leancodec.MarkString(p+1, v.Task),
		Agent: leancodec.MarkString(p+2, v.Agent),
		Run:   leancodec.MarkString(p+3, v.Run),
		Wait:  leancodec.MarkString(p+4, v.Wait),
	}
}

func PutRefusal(w *leancodec.Writer, v sessions.Refusal) {
	w.String(string(v.Event))
	w.String(v.Agent)
	w.String(v.Wait)
	w.String(v.Cause)
}

func GetRefusal(r *leancodec.Reader) sessions.Refusal {
	return sessions.Refusal{
		Event: sessions.EventKind(r.String()),
		Agent: r.String(),
		Wait:  r.String(),
		Cause: r.String(),
	}
}

func MarkRefusal(p int64, v sessions.Refusal) sessions.Refusal {
	return sessions.Refusal{
		Event: sessions.EventKind(leancodec.MarkString(p+1, string(v.Event))),
		Agent: leancodec.MarkString(p+2, v.Agent),
		Wait:  leancodec.MarkString(p+3, v.Wait),
		Cause: leancodec.MarkString(p+4, v.Cause),
	}
}

func PutEffect(w *leancodec.Writer, v sessions.Effect) {
	w.Int64(int64(v.ID))
	w.String(string(v.Kind))
	PutStartSession(w, v.StartSession)
	PutStopSession(w, v.StopSession)
	PutPodWork(w, v.PodWork)
	PutSavedWork(w, v.SavedWork)
	PutAdmitted(w, v.ReturnSlot)
	PutAgentLaunch(w, v.Launch)
	w.Int64(int64(v.At))
	leancodec.PutOpen(w, v.Open)
	leancodec.PutClose(w, v.Close)
	leancodec.PutMoot(w, v.Moot)
	PutUp(w, v.Up)
	PutDown(w, v.Down)
	PutAgentFacts(w, v.Facts)
	PutTell(w, v.Tell)
	PutWake(w, v.Wake)
	PutRefusal(w, v.Refused)
}

func GetEffect(r *leancodec.Reader) sessions.Effect {
	return sessions.Effect{
		ID:           core.EffectID(r.Int64()),
		Kind:         sessions.EffectKind(r.String()),
		StartSession: GetStartSession(r),
		StopSession:  GetStopSession(r),
		PodWork:      GetPodWork(r),
		SavedWork:    GetSavedWork(r),
		ReturnSlot:   GetAdmitted(r),
		Launch:       GetAgentLaunch(r),
		At:           core.Time(r.Int64()),
		Open:         leancodec.GetOpen(r),
		Close:        leancodec.GetClose(r),
		Moot:         leancodec.GetMoot(r),
		Up:           GetUp(r),
		Down:         GetDown(r),
		Facts:        GetAgentFacts(r),
		Tell:         GetTell(r),
		Wake:         GetWake(r),
		Refused:      GetRefusal(r),
	}
}

func MarkEffect(p int64, v sessions.Effect) sessions.Effect {
	return sessions.Effect{
		ID:           core.EffectID(leancodec.MarkInt64(p+1, int64(v.ID))),
		Kind:         sessions.EffectKind(leancodec.MarkString(p+2, string(v.Kind))),
		StartSession: MarkStartSession(p+3, v.StartSession),
		StopSession:  MarkStopSession(p+4, v.StopSession),
		PodWork:      MarkPodWork(p+5, v.PodWork),
		SavedWork:    MarkSavedWork(p+6, v.SavedWork),
		ReturnSlot:   MarkAdmitted(p+7, v.ReturnSlot),
		Launch:       MarkAgentLaunch(p+8, v.Launch),
		At:           core.Time(leancodec.MarkInt64(p+9, int64(v.At))),
		Open:         leancodec.MarkOpen(p+10, v.Open),
		Close:        leancodec.MarkClose(p+11, v.Close),
		Moot:         leancodec.MarkMoot(p+12, v.Moot),
		Up:           MarkUp(p+13, v.Up),
		Down:         MarkDown(p+14, v.Down),
		Facts:        MarkAgentFacts(p+15, v.Facts),
		Tell:         MarkTell(p+16, v.Tell),
		Wake:         MarkWake(p+17, v.Wake),
		Refused:      MarkRefusal(p+18, v.Refused),
	}
}
