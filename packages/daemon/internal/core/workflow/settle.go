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
// (EventSettle), in order: where no task verifies, the end of each wait for a verifying
// (releaseVerifying), the attestation settle, the end of the issue's own runs that are over, the
// release of its own retro held for its children, the join of its own tasks whose join wait a
// re-admission carried, the return of each task whose own head's read lacks an input
// (returnLacking), the release of each agent a returned input waits for from that input's stale
// attesters (releaseBlockingAttesters), and the end of the runs that release made over
// (endOverRuns again). The engine's settle of a fact (SettleFact) reads the other issues of the tree
// too; what it decides of them stays the engine's.
func settle(s State, at core.Time) (State, []Effect) {
	st := &stepping{s: s, at: at}
	st.releaseVerifying()
	st.settleAttestations()
	st.endOverRuns(nil)
	st.releaseHeldRetro()
	st.joinCarried()
	st.returnLacking()
	st.releaseBlockingAttesters()
	st.endOverRuns(nil)
	return st.s, st.effects
}

// releaseBlockingAttesters frees the agent an input sent back to implementation waits for from
// that input's stale attesters. For each start the core holds waiting for its agent (a wait it
// owns, Episode not 0, of the issue's generation, still valid, invalidAgentWait, and held by none of
// the issue's children) whose task runs at its last implementation step, the task is such an
// input, and it needs the agent that start runs under (startIdentity, as agentWaitReady reads it).
// Each attester of that input holding that agent in an open run (rejoinBlockingAttesters) reads a
// head the input no longer stands at, and the input cannot pass while that run holds its agent: the
// attester is rejoined, so its join waits for the input's next pass, and the run end after this pass
// ends its run. Its step then waits for its join, so the record's running steps, which each load
// reads again (RunningAgents), hold it no more and the agent is free to the input's start. The pass
// runs after every other pass of the settle, so it reads every return the settle's own passes made
// (returnLacking's among them). A settle after it releases nothing more: a released attester waits
// for its join, and its run is ended.
//
// Obligations (C5): those of each rejoin: the attester's owed tasks are withdrawn as entry
// superseded; it opens and closes none.
func (st *stepping) releaseBlockingAttesters() {
	if !st.s.Attests || st.s.Lingers {
		return
	}
	for _, w := range st.s.AgentWaiters {
		if w.Episode == 0 || w.Generation != st.s.Generation || w.ChildrenHeld || invalidAgentWait(st.s, w) != "" {
			continue
		}
		ui, ok := taskIndex(st.s.Tasks, w.Task)
		if !ok {
			continue
		}
		input := st.s.Tasks[ui]
		step, ok := stepAt(input, input.At)
		if !ok || input.State != TaskRunning || input.AgentHeldByChildren || input.At != lastImplementation(input) {
			continue
		}
		st.rejoinBlockingAttesters(input.ID, startIdentity(st.s, input, step, w.Claim))
	}
}

// rejoinBlockingAttesters rejoins each attester of the task input that holds the agent identity in
// an open run: a task other than input that runs at a step waiting for nothing, held by none of the
// issue's children, that implements nothing, whose step there holds an agent (no owner's step, no
// merge) and attests input (attestedInputs), whose agent there (startIdentity) matches identity, and
// that has an open run of the issue's generation at that place and role. It is rejoined
// (rejoinAttester, not carried), as the attestation settle rejoins a task, whether or not its own
// work is on main: a task that implements nothing rejoins without replaying work already on main.
// While a task verifies, rejoinAttester moves nothing, so the attester keeps its run. An attester of
// another input, or on another agent, keeps its run.
func (st *stepping) rejoinBlockingAttesters(input string, identity agentIdentity) {
	for i, t := range st.s.Tasks {
		step, ok := stepAt(t, t.At)
		if !ok || t.ID == input || t.State != TaskRunning || t.Wait != "" || t.AgentHeldByChildren || implements(t) ||
			step.Owner || step.Phase == Merging || !slices.Contains(attestedInputs(st.s, t, t.At), input) ||
			!agentsMatch(identity, startIdentity(st.s, t, step, claimOf(st.s, t, t.At))) ||
			!slices.ContainsFunc(st.s.OpenRuns, func(r OpenRun) bool {
				return r.Generation == st.s.Generation && r.Task == t.ID && r.Place == t.At && r.Role == step.Role
			}) {
			continue
		}
		st.rejoinAttester(i, false)
	}
}

// returnsLacking says whether the settle's return pass returns task t of s: the plan attests, the tree
// does not linger, t's own pull request did not merge to main (it would stand as on main,
// standsOnMain, or as merged at the merge's gate, mergeAttested; a merge into another issue's branch
// is no merge of its work), t passed, or merges and waits for attestation at the merge's gate, which
// has not merged it, and t is in one of the pass's cases: its own head's read stands and lacks an
// input (readLacksInput); or it implements and cannot be read, no run of it at its place standing in
// the current generation (unreadable). While a task verifies the pass holds such a task instead
// (returnLacking).
func returnsLacking(s State, t Task) bool {
	return s.Attests && !s.Lingers && !onMain(t) &&
		(t.State == TaskPassed || t.State == TaskRunning && t.Wait == WaitAttestation && Merges(t)) &&
		(readLacksInput(s, t) || implements(t) && unreadable(s, t))
}

// rejoinsUnread says whether the settle's return pass rejoins task t of s (rejoinAttester: a new join,
// its own step runs again): the plan attests, the tree does not linger, t's work is not on main (it
// stands as on main and holds no task), t passed, or merges and waits for attestation at the merge's
// gate, implements nothing, and cannot be read (unreadable). While a task verifies rejoinAttester
// holds such a task instead.
func rejoinsUnread(s State, t Task) bool {
	return s.Attests && !s.Lingers && !onMain(t) &&
		(t.State == TaskPassed || t.State == TaskRunning && t.Wait == WaitAttestation && Merges(t)) &&
		!implements(t) && unreadable(s, t)
}

// lackingWhy is what the return of t of s carries to its implementer, as the task u the stepping holds
// of its id. Where its head's read lacks inputs (readLacksInput), its joined head and each input that
// head does not contain (lackingInputs), which the start names for its implementer to merge; else no
// read can serve it (unreadable): its passed head, marked as having no run in this generation
// (Unread).
func lackingWhy(s State, t, u Task) FailedInput {
	if readLacksInput(s, t) {
		return FailedInput{Task: t.ID, Place: t.At, Input: t.ID, Head: u.JoinedHead, Lacking: lackingInputs(s, t)}
	}
	return FailedInput{Task: t.ID, Place: t.At, Input: t.ID, Head: u.PassedHead, Unread: true}
}

// returnLacking is the settle's return pass: each task of the state the pass begins with that the pass
// returns (returnsLacking) goes back to its last implementation step (returnInput): it runs again, its
// Pass raised, and its start, the ordinary start of that step, is owed or held carrying its own head as
// the one that failed, so its implementer brings the input in, or makes the head the current
// generation can read; a task that merges reaches the merge's gate again only through a read of its
// new head. Each task it rejoins (rejoinsUnread) goes back to its first attesting place through
// rejoinAttester: a new join is asked, and its own step runs again. A task whose own pull request
// merged to main stays: it stands as on main and holds no task, or stands as merged at the merge's
// gate. While a task of the state the pass begins with verifies (aTaskVerifies), the pass returns and
// rejoins nothing: returnInput, the one function that returns an input, holds each task the pass would
// return, and rejoinAttester each it would rejoin; each stays where it stands, and a passed one, or one
// that waits for its attestation, records the verifying it waits for (waitVerifying).
//
// Obligations (C5): it opens what each return's entry opens (the step obligation of the task it
// owes, or the start obligation of a busy agent's held start) and withdraws what that entry
// supersedes; a rejoin withdraws the task's owed tasks as entry superseded and opens nothing; a wait
// for a verifying opens, closes and withdraws none.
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
		} else if rejoinsUnread(s0, t) {
			st.rejoinAttester(ii, false)
		}
	}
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
// and not ended again, so the end that move named stands; every other run it drops it ends.
//
// Obligations (C5): it withdraws, as run end (core.RunEnd), the step obligation of each task Owed
// still holds for a run it ends, before that run's end_step, since the run the task was owed for is
// over, but for the run starting again at its own entry (starting.Entry not 0, of starting's Task,
// Place, Role and Entry: the engine's startAgainAt): the new run carries that entry, so the task owed
// for it stays owed; it opens and closes none.
func (st *stepping) endOverRuns(starting *StartPlace) {
	// Effects already written before this pass. A move's end_step among them names a run a move
	// already ended; a stopped end_step among them is an earlier run end's (the settle runs two), of
	// a run that pass already dropped, and ends nothing here. The end_steps this pass writes come
	// after, and are not read here, so a second over run of the same task and place is still ended.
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

// endedInStep says whether a move of this step already ended r: a move's end_step of r's task and
// place among settled, the effects written before endOverRuns began, which a move writes only for a
// run of the issue's own generation. A move's end_step is never stopped: a stopped one is a run
// end's (an earlier run end of the same settle), which names the run it ended and no other, so it
// ends no other run of the same task and place.
func (st *stepping) endedInStep(r OpenRun, settled int) bool {
	return r.Generation == st.s.Generation && slices.ContainsFunc(st.effects[:settled], func(e Effect) bool {
		return e.Kind == EffectEndStep && e.Step.Result != ResultStopped && e.Step.Task == r.Task && e.Step.Place == r.Place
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
