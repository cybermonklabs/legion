package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

type OpenRun struct {
	Generation int64
	Task       string
	Place      int64
	Role       string
	Claim      string
	Entry      int64
	RetroOpen  bool
}

func settle(s State, at core.Time) (State, []Effect) {
	st := &stepping{s: s, at: at}
	st.releaseVerifying()
	st.settleAttestations()
	st.endOverRuns(nil)
	st.releaseHeldRetro()
	st.joinCarried()
	st.returnLacking()
	return st.s, st.effects
}

func returnsLacking(s State, t Task) bool {
	return s.Attests && !s.Lingers && !onMain(t) &&
		(t.State == TaskPassed || t.State == TaskRunning && t.Wait == WaitAttestation && Merges(t)) &&
		(readLacksInput(s, t) || implements(t) && unreadable(s, t) || implements(t) && passMoved(s, t))
}

func rejoinsUnread(s State, t Task) bool {
	return s.Attests && !s.Lingers && !onMain(t) &&
		(t.State == TaskPassed || t.State == TaskRunning && t.Wait == WaitAttestation && Merges(t)) &&
		!implements(t) && (unreadable(s, t) || passMoved(s, t))
}

func passMoved(s State, t Task) bool {
	return (t.State == TaskPassed || WaitsAtMergeGate(t)) && readStands(s, t) && movedFrom(t, t.JoinedHead)
}

func lackingWhy(s State, t, u Task) FailedInput {
	if readLacksInput(s, t) {
		return FailedInput{Task: t.ID, Place: t.At, Input: t.ID, Head: u.JoinedHead, Lacking: lackingInputs(s, t)}
	}
	if passMoved(s, t) {
		return FailedInput{Task: t.ID, Place: t.At, Input: t.ID, Head: u.JoinedHead, Moved: t.PullHead}
	}
	return FailedInput{Task: t.ID, Place: t.At, Input: t.ID, Head: u.PassedHead, Unread: true}
}

func forwardWaits(s State, t Task) (string, bool) {
	if !s.Attests || s.Lingers || onMain(t) {
		return "", false
	}
	if t.State == TaskPassed || t.State == TaskRunning && WaitsAtMergeGate(t) {
		return t.JoinedHead, forwardDue(t, t.JoinedHead)
	}
	step, ok := stepAt(t, t.At)
	if t.State != TaskRunning || t.Wait != WaitAttestation || !ok || step.Phase != Reviewing {
		return "", false
	}
	row := rowAt(s.Rows, t.ID, t.At, step.Role)
	if !approvedOnReport(row) {
		return "", false
	}
	return row.Decision.Head, forwardDue(t, row.Decision.Head)
}

func (st *stepping) returnLacking() {
	if !st.s.Attests || st.s.Lingers {
		return
	}
	s0 := st.s
	for _, t := range s0.Tasks {
		ii, ok := taskIndex(st.s.Tasks, t.ID)
		if !ok {
			continue
		}
		u := st.s.Tasks[ii]
		if place := lastImplementation(u); returnsLacking(s0, t) && place != 0 {
			st.returnInput(ii, place, lackingWhy(s0, t, u), Handoff{})
		} else if rejoinsUnread(s0, t) && len(u.Line) > 0 {
			st.rejoinAttester(ii, false)
		} else if head, due := forwardWaits(s0, t); due {
			st.readForward(t, head)
		}
	}
}

// settleSignOffs moves on each task the owner signed off at its acceptance (signedOff), in task
// order, where the tree does not linger and none of the three holds on the acceptance holds it
// (signOffHeld): the task moves as a pass of its acceptance moves it, carrying the report of the
// step the owner accepted (acceptedReport), the acceptance's run ended passed, and tells the owner
// nothing, since the owner signed off. On a plan that attests the move is moveOn's too: passAttested
// writes the task's passed and joined heads and holds a task that merges at the merge's gate, where
// it waits for its attestation at the acceptance (the review of cybermonklabs/legion#11047, M1: the
// core takes the sign-off's move on every plan). A hold refuses every sign-off, and a task that
// stands anywhere else is left. Each round of the attestation settle begins with this pass
// (settleAttestations).
// Obligations (C5): those of the moves it makes: a move opens what the entry of the task's next
// place opens (the step obligation of the task it owes there, or the start obligation of a busy
// agent's held start) and withdraws what that entry supersedes; a move past the task's last place
// opens, closes and withdraws none.
func (st *stepping) settleSignOffs() {
	if st.s.Lingers || signOffHeld(st.s) {
		return
	}
	for ti := range st.s.Tasks {
		t := st.s.Tasks[ti]
		if !SignedOff(st.s, t) {
			continue
		}
		step, _ := stepAt(t, t.At)
		row := rowAt(st.s.Rows, t.ID, t.At, step.Role)
		entry, _ := entryRun(st.s.Runs, t.ID, t.At, step.Role)
		_, worked := endingOf(st.s, t, Accepting, row, entry)
		owed := len(st.effects)
		st.moveOn(ti, acceptedReport(st.s, t), Notice{}, worked)
		st.acceptedMove(step.Phase, t, owed)
	}
}

// signOffHeld says whether one of the three holds on the issue's acceptance holds it
// (acceptanceHoldOf, the one reader of the holds).
func signOffHeld(s State) bool {
	_, _, holds := acceptanceHoldOf(s)
	return holds
}

// SignedOff says whether t stands signed off at its owner's acceptance: running there with no wait
// and the acceptance's row completed, which is how the loader presents the owner's sign-off. A
// sign-off is of one visit: the store clears a place's sign-off when that place's next run starts,
// and the entry into the acceptance (enter) and a rejoin into it (rejoinedRow) clear its row's
// completion, which the save then deletes from the store, so a completed row of the acceptance t
// stands at is a sign-off of this visit. The settle's sign-off pass moves such a task, and the
// loader reads its pull request for that move.
func SignedOff(s State, t Task) bool {
	step, ok := stepAt(t, t.At)
	return ok && t.State == TaskRunning && t.Wait == "" && step.Phase == Accepting &&
		rowAt(s.Rows, t.ID, t.At, step.Role).Completed != 0
}

// acceptedReport is the report the sign-off of t's acceptance hands on: the report of the step
// before it, the step the owner accepted, read as lastReport reads a step's report; none where the
// acceptance is t's first step, as on the line of a task that implements nothing whose one step is
// the owner's acceptance (the engine's acceptedReport).
func acceptedReport(s State, t Task) Handoff {
	return reportAt(s, t, t.At-1)
}

func settleStart(s State, at core.Time, starting StartPlace) (State, []Effect) {
	st := &stepping{s: s, at: at}
	st.endOverRuns(&starting)
	return st.s, st.effects
}

func (st *stepping) endOverRuns(starting *StartPlace) {
	settled := len(st.effects)
	var open []OpenRun
	for _, r := range st.s.OpenRuns {
		if !runOver(st.s, r, starting) {
			open = append(open, r)
			continue
		}
		if st.endedInStep(r, settled) {
			continue
		}
		restarts := starting != nil && starting.Entry != 0 && r.Task == starting.Task && r.Place == starting.Place &&
			r.Role == starting.Role && r.Entry == starting.Entry
		if r.Entry > 0 && !restarts {
			st.mootOwed(func(o Owed) bool { return o.Task == r.Task && o.Role == r.Role && o.Entry == r.Entry }, core.RunEnd)
		}
		st.emit(Effect{Kind: EffectEndStep, Step: StepRecord{Task: r.Task, Place: r.Place, Role: r.Role, Claim: r.Claim, Entry: r.Entry,
			Result: ResultStopped, Generation: r.Generation}})
	}
	if len(open) != len(st.s.OpenRuns) {
		st.s.OpenRuns = open
	}
}

func runOver(s State, r OpenRun, starting *StartPlace) bool {
	if starting != nil && r.Task == starting.Task && r.Place == starting.Place {
		return true
	}
	if r.RetroOpen {
		return false
	}
	if r.Generation != s.Generation {
		return true
	}
	ti, ok := taskIndex(s.Tasks, r.Task)
	if !ok {
		return true
	}
	t := s.Tasks[ti]
	place, stands := stepStanding(t)
	if !stands || place != r.Place {
		return true
	}
	return s.Lingers && (t.Line[place-1].Phase != Merging || s.MergeCannotLand)
}

func stepStanding(t Task) (int64, bool) {
	if t.State != TaskRunning && t.State != TaskHeld || t.Wait != "" {
		return 0, false
	}
	if _, ok := stepAt(t, t.At); !ok {
		return 0, false
	}
	return t.At, true
}

func (st *stepping) endedInStep(r OpenRun, settled int) bool {
	return r.Generation == st.s.Generation && slices.ContainsFunc(st.effects[:settled], func(e Effect) bool {
		return e.Kind == EffectEndStep && e.Step.Task == r.Task && e.Step.Place == r.Place
	})
}

func (st *stepping) releaseHeldRetro() {
	if st.s.OutOfWorkflow || st.s.Lingers || st.s.TreeWaits {
		return
	}
	for ti := range st.s.Tasks {
		t := st.s.Tasks[ti]
		if _, ok := stepAt(t, t.At); !ok || t.State != TaskHeldForChildren {
			continue
		}
		if _, at := heldBefore(t); !at {
			continue
		}
		if hold, holds := retroHoldOf(st.s, t); holds {
			st.holdRetro(ti, t, hold, Notice{})
			continue
		}
		t.State, t.RetroHeldMovedBack = TaskRunning, false
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		st.s.MovedAt = st.at
		st.enter(t, false, lastReport(st.s, t), "", Notice{})
	}
}

func lastReport(s State, t Task) Handoff {
	return reportAt(s, t, stepCount(t))
}

// reportAt is the report of the step at place on t's line: its row's handoff, every field of it,
// named by its phase's word where the step's role writes that record; none where place is no step
// of the line (stepAt). acceptedReport and lastReport read a step's report through it alone.
func reportAt(s State, t Task, place int64) Handoff {
	step, ok := stepAt(t, place)
	if !ok {
		return Handoff{}
	}
	row := rowAt(s.Rows, t.ID, place, step.Role)
	word, writer := handoffOf(step.Phase)
	if writer != step.Role {
		word = ""
	}
	return Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit, Verdict: row.Verdict,
		Summary: row.Summary, Body: row.Report, Record: row.Record}
}

func (st *stepping) joinCarried() {
	if st.s.Lingers {
		return
	}
	for ti := range st.s.Tasks {
		t := st.s.Tasks[ti]
		step, ok := stepAt(t, t.At)
		if !ok || t.State != TaskRunning || t.Wait != WaitJoin || !t.JoinUnqueued || t.AgentHeldByChildren {
			continue
		}
		t.JoinUnqueued = false
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		st.emit(Effect{Kind: EffectJoin, Join: Join{Task: t.ID, Attempt: t.JoinAttempt, Role: step.Role, Place: t.At, Phase: step.Phase,
			Carried: true}})
	}
}
