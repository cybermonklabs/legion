package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// OpenRun is one run of the issue's own steps the record holds open (record.Store.OpenRuns): opened
// by a start, or by the daemon's boot for a run no start of this release counted
// (OpenUncountedRuns), and not yet ended. Generation is the run of the issue it is of; Task, Place,
// Role, Claim and Entry name it as a Run does, its Place read on the line of the issue's plan in
// force, whatever the run's generation, so a run's place and a place starting again compare as the
// engine compares the record's places (0 for a place that line does not hold, the retro beside the
// merge among them), and its Entry 0 where no start raised one; RetroOpen says it is its
// generation's retro and that retro of no phase, after the close or beside the merge, is open
// (record.RunRetro.Open).
type OpenRun struct {
	Generation int64
	Task       string
	Place      int64
	Role       string
	Claim      string
	Entry      int64
	RetroOpen  bool
}

// settle is the settle pass over the issue's own state once a fact of the engine decided it
// (EventSettle), in order: the attestation settle, the owner's sign-offs on a plan that does not
// attest, the end of the issue's own runs that are over, the release of its own retro held for its
// children, and the join of its own tasks whose join wait a re-admission carried. The engine's
// settle of a fact (SettleFact) reads the other issues of the tree too; what it decides of them
// stays the engine's.
func settle(s State, at core.Time) (State, []Effect) {
	st := &stepping{s: s, at: at}
	st.settleAttestations()
	st.settleSignOffs()
	st.endOverRuns(nil)
	st.releaseHeldRetro()
	st.joinCarried()
	return st.s, st.effects
}

// settleSignOffs moves on each task the owner signed off at its acceptance (signedOff), in task
// order, where the plan does not attest, the tree does not linger and none of the three holds on the
// acceptance holds it (signOffHeld): the task moves as a pass of its acceptance moves it, carrying
// the report of the step the owner accepted (acceptedReport), the acceptance's run ended passed, and
// tells the owner nothing, since the owner signed off. A hold refuses every sign-off, and a task
// that stands anywhere else is left. An attesting plan's sign-off is the attestation settle's.
//
// Obligations (C5): those of the moves it makes: a move opens what the entry of the task's next
// place opens (the step obligation of the task it owes there, or the start obligation of a busy
// agent's held start) and withdraws what that entry supersedes; a move past the task's last place
// opens, closes and withdraws none.
func (st *stepping) settleSignOffs() {
	if st.s.Attests || st.s.Lingers || signOffHeld(st.s) {
		return
	}
	for ti := range st.s.Tasks {
		t := st.s.Tasks[ti]
		if !signedOff(st.s, t) {
			continue
		}
		step, _ := stepAt(t, t.At)
		row := rowAt(st.s.Rows, t.ID, t.At, step.Role)
		entry, _ := entryRun(st.s.Runs, t.ID, t.At, step.Role)
		_, worked := endingOf(st.s, t, Accepting, row, entry)
		st.moveOn(ti, acceptedReport(st.s, t), Notice{}, worked)
	}
}

// signOffHeld says whether one of the three holds on the issue's acceptance holds it, in the order
// retroHoldOf reads them: an issue beneath it still in the workflow (Beneath), a root that rests on
// its approval (Resting), an open Dispatch child (OpenChildren).
func signOffHeld(s State) bool {
	return len(s.Beneath) > 0 || len(s.Resting) > 0 || len(s.OpenChildren) > 0
}

// signedOff says whether t stands signed off at its owner's acceptance: running there with no wait,
// a step before it, the step the sign-off accepts, and the acceptance's row completed, which is how
// the loader presents the owner's sign-off. The store clears a place's sign-off when that place's
// next run starts, so a completed row of the acceptance t stands at is a sign-off of this visit.
func signedOff(s State, t Task) bool {
	step, ok := stepAt(t, t.At)
	_, before := stepAt(t, t.At-1)
	return ok && t.State == TaskRunning && t.Wait == "" && step.Phase == Accepting && before &&
		rowAt(s.Rows, t.ID, t.At, step.Role).Completed != 0
}

// acceptedReport is the report the sign-off of t's acceptance hands on: the report of the step
// before it, the step the owner accepted, read as lastReport reads a step's report.
func acceptedReport(s State, t Task) Handoff {
	step, _ := stepAt(t, t.At-1)
	row := rowAt(s.Rows, t.ID, t.At-1, step.Role)
	word, writer := handoffOf(step.Phase)
	if writer != step.Role {
		word = ""
	}
	return Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit, Verdict: row.Verdict,
		Summary: row.Summary, Body: row.Report}
}

// settleStart is the settle before a start of starting's task at its place (EventSettleStart, the
// engine's settleStart): it ends the issue's own runs that are over (endOverRuns), the run of the
// place starting again among them (runOver), and runs no other pass of a settle.
//
// Obligations (C5): those of the run end alone: it withdraws, as run end, the step obligation of
// each task Owed still holds for a run it ends, the run of the place starting again among them; it
// opens and closes none.
func settleStart(s State, at core.Time, starting StartPlace) (State, []Effect) {
	st := &stepping{s: s, at: at}
	st.endOverRuns(&starting)
	return st.s, st.effects
}

// endOverRuns ends each of the issue's own open runs that is over (runOver, with starting the place a
// start is about to begin at, nil for none), in OpenRuns' order, and drops it from OpenRuns (the
// engine's settleRuns, of the loaded issue alone): end_step names the run, its Generation among it,
// with Result stopped, an end no move named. A run a move of this same step already ended is dropped
// and not ended again, so the end that move named stands.
//
// Obligations (C5): it withdraws, as run end (core.RunEnd), the step obligation of each task Owed
// still holds for a run it ends, before that run's end_step, since the run the task was owed for is
// over; it opens and closes none.
func (st *stepping) endOverRuns(starting *StartPlace) {
	// Effects already written before this pass: an end_step among them is a move's, so a run it
	// names is one a move already ended. The end_steps this pass writes come after, and are not read
	// here, so a second over run of the same task and place is still ended.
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
		if r.Entry > 0 {
			st.mootOwed(func(o Owed) bool { return o.Task == r.Task && o.Role == r.Role && o.Entry == r.Entry }, core.RunEnd)
		}
		st.emit(Effect{Kind: EffectEndStep, Step: StepRecord{Task: r.Task, Place: r.Place, Role: r.Role, Claim: r.Claim, Entry: r.Entry,
			Result: ResultStopped, Generation: r.Generation}})
	}
	if len(open) != len(st.s.OpenRuns) {
		st.s.OpenRuns = open
	}
}

// runOver is the end rule (the engine's runOver) of r, a run of the issue's own, where starting, nil
// for none, is the place a start is about to begin at. The run of the place starting again is over,
// whatever its generation and its retro. Otherwise it is never over while its retro of no phase is
// open (RetroOpen), which runs after the issue left its phases; and it is over where it is of
// another generation than the issue's, where its task is no task of the issue's plan, where its task
// stands in no step at r's place (stepStanding), or, where it does stand there, while the issue's
// tree lingers, unless that step is the task's merge and that merge can still land in the linger
// (MergeCannotLand false, the engine's mergeCanLand). The linger rule of the other members of the
// tree stays the engine's.
//
// Obligations (C5): runOver decides alone, and opens, closes and withdraws nothing. A run the place
// starting again or the tree's linger makes over is ended by endOverRuns, which withdraws, as run
// end, the step obligation of the task still owed for it.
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

// stepStanding is the place of the step t stands in (the engine's standingStep): its place where it
// runs, or is held for a cause other than its children, and its step waits for nothing. A task
// whose step waits for its join, its agent or its attestation, one held for its children or
// waiting on them, and one past its steps stand in none.
func stepStanding(t Task) (int64, bool) {
	if t.State != TaskRunning && t.State != TaskHeld || t.Wait != "" {
		return 0, false
	}
	if _, ok := stepAt(t, t.At); !ok {
		return 0, false
	}
	return t.At, true
}

// endedInStep says whether a move of this step already ended r: an end_step of r's task and place
// among settled, the effects written before endOverRuns began (a move's ends, not this pass's own),
// which a move writes only for a run of the issue's own generation.
func (st *stepping) endedInStep(r OpenRun, settled int) bool {
	return r.Generation == st.s.Generation && slices.ContainsFunc(st.effects[:settled], func(e Effect) bool {
		return e.Kind == EffectEndStep && e.Step.Task == r.Task && e.Step.Place == r.Place
	})
}

// releaseHeldRetro releases the issue's own task held before its retro for its children (the
// engine's StartHeldRetro, of the loaded issue alone; the release of the other held parents of the
// tree stays the engine's), where the issue is in the workflow and its tree runs (neither Lingers nor
// TreeWaits). Where one of the three holds on the acceptance still holds the task, the owner is told
// that hold where no notice of the retro's run named it (holdRetro). Where none does, the task runs
// again where it stands, MovedAt is the settle's time, and its retro, or on the line of the retro
// beside the merge its merge, is entered as the pass of its last step would have entered it,
// carrying that step's report (lastReport); the release tells no notice of its own, since the hold's
// notice told the owner what its release starts.
//
// Obligations (C5): an entry opens the step obligation of the task it owes at that place, or, where
// that place's agent is busy, the start obligation of the start it holds; it withdraws, as entry
// superseded, a task still owed at that place and role and the task's earlier held start. A hold it
// tells opens none. It closes none.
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
		t.State = TaskRunning
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		st.s.MovedAt = st.at
		st.enter(t, false, lastReport(st.s, t), "", Notice{})
	}
}

// lastReport is the report of t's last step, which the pass of that step carries into the place
// after it: its row's handoff, named by its phase's word where the step's role writes that record.
func lastReport(s State, t Task) Handoff {
	place := stepCount(t)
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
		Summary: row.Summary, Body: row.Report}
}

// joinCarried makes the join of the issue's own running tasks whose join wait a re-admission carried
// from a generation the issue has left (the engine's joinAgain, of the loaded issue alone): each
// running task whose step waits for its join, whose join no row of the issue's generation makes
// (JoinUnqueued), and whose start the issue's wait on its open children does not hold, is joined at
// its own JoinAttempt (join, Carried, keeping the start the task's row keeps). A tree that lingers
// joins nothing, as no move starts anything there.
//
// Obligations (C5): it opens, closes and withdraws none: a join owes no task to a claim, and the
// start it holds is owed only once the join is made.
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
