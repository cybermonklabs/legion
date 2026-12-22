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

// settle applies the issue's own changes after a fact. The engine settles other issues in the tree
// separately.
func settle(s State, at core.Time) (State, []Effect) {
	st := &stepping{s: s, at: at}
	st.releaseVerifying()
	st.settleAttestations()
	st.endOverRuns(nil)
	st.releaseHeldRetro()
	st.joinCarried()
	st.oweCarriedReruns()
	st.returnLacking()
	return st.s, st.effects
}

// oweCarriedReruns starts again, in place, the first stale step of each task that stands at its
// merge with reruns that nothing starts in the issue's generation (rerunStarted): a re-admission
// carries a task's reruns into a new generation, while the end of the old generation's runs and of
// its held and owed starts (endOverRuns, the agent wait's withdrawal) leaves none of the rerun's own
// starts standing, so without this the task stays idle at its merge with its merger told to hold
// (CHECK's S3OnMain finding of 2026-12-20 18:16Z); and in the issue's own generation a stale step
// whose start nothing owes or holds, and whose run is not open, is started again the same way, as
// the first rerun a reset bound while the task was held at its merge is at the first settle after its
// release (resetOn). It owes the start as the merge's entry does (oweRerun), told why the task's
// reruns are owed (Task.RerunWhy). A task whose merge stood on a pull request a replacement since
// took the place of (ReplacedAtMerge) owes what the replacement owes instead (resetForReplacement),
// whether or not something starts its old first rerun, where the settle loaded the replacement's
// row; where it loaded another pull request (another task's, the settle's subject), that reset waits
// for a fact that loads the replacement, and the task's carried first rerun is started as any other's.
// A lingering tree starts no rerun, as it releases no held retro (releaseHeldRetro) and starts no
// held start (agentAvailable): where its merge cannot land, the settle's run end (runOver) ends the
// first rerun's run, and a start owed again would raise it anew at each fact.
func (st *stepping) oweCarriedReruns() {
	for ti, t := range st.s.Tasks {
		if ReplacedAtMerge(t) && st.resetForReplacement(ti) {
			continue
		}
		if st.s.Lingers || !rerunStanding(t) || len(t.Reruns) == 0 || rerunStarted(st.s, t, t.Reruns[0]) {
			continue
		}
		st.oweRerun(ti)
	}
}

// rerunStarted says whether something starts or runs t's stale step at place in s's generation: a
// start the core owes there, a start held there for its agent in the generation, or an open run
// there of the generation. A run raised there that is no longer open runs nothing: the step's pass
// before the merge, or a rerun's run a settle ended, as one of a task whose step waits (runOver).
func rerunStarted(s State, t Task, place int64) bool {
	return slices.ContainsFunc(s.Owed, func(o Owed) bool { return o.Task == t.ID && o.Place == place }) ||
		slices.ContainsFunc(s.AgentWaiters, func(w AgentWaiter) bool {
			return w.Generation == s.Generation && w.Task == t.ID && w.Place == place
		}) ||
		slices.ContainsFunc(s.OpenRuns, func(r OpenRun) bool { return r.Generation == s.Generation && r.Task == t.ID && r.Place == place })
}

// returnsLacking says whether the settle's last pass returns task t of s: the plan attests, the tree
// does not linger, t's own pull request did not merge to main (it would stand as on main,
// standsOnMain, or as merged at the merge's gate, mergeAttested; a merge into another issue's branch
// is no merge of its work), t passed, or merges and waits for attestation at the merge's gate, which
// has not merged it, and t is in one of the pass's cases: its own head's read stands and lacks an
// input (readLacksInput); or it implements and cannot be read, no run of it at its place standing in
// the current generation (unreadable); or it implements and its pass went stale (passMoved).
// While a task verifies, the pass holds an eligible return instead (returnLacking).
func returnsLacking(s State, t Task) bool {
	return s.Attests && !s.Lingers && !onMain(t) &&
		(t.State == TaskPassed || t.State == TaskRunning && t.Wait == WaitAttestation && Merges(t)) &&
		(readLacksInput(s, t) || implements(t) && unreadable(s, t) || implements(t) && passMoved(s, t))
}

// rejoinsUnread says whether the settle's last pass rejoins task t of s (rejoinAttester: a new join,
// its own step runs again): the plan attests, the tree does not linger, t's work is not on main (it
// stands as on main and holds no task), t passed, or merges and waits for attestation at the merge's
// gate, implements nothing, and cannot be read (unreadable) or its pass went stale (passMoved).
// While a task verifies, rejoinAttester holds an eligible rejoin instead.
func rejoinsUnread(s State, t Task) bool {
	return s.Attests && !s.Lingers && !onMain(t) &&
		(t.State == TaskPassed || t.State == TaskRunning && t.Wait == WaitAttestation && Merges(t)) &&
		!implements(t) && (unreadable(s, t) || passMoved(s, t))
}

// passMoved says whether t's pass went stale: t passed or waits at its merge's gate
// (WaitsAtMergeGate), a read of its own joined head, the head of its last own pass, stands
// (readStands), and a commit that is no merge of main moved its own pull request off that head
// (movedFrom), so no read of that head makes it current (passedHeadCurrent) and its steps run
// again.
func passMoved(s State, t Task) bool {
	return (t.State == TaskPassed && len(t.Reruns) == 0 || WaitsAtMergeGate(t)) && readStands(s, t) && movedFrom(t, t.JoinedHead)
}

// lackingWhy is what the return of t of s carries to its implementer, as the task u the stepping holds
// of its id. Where its head's read lacks inputs (readLacksInput), its joined head and each input that
// head does not contain (lackingInputs), which the start names for its implementer to merge; where its
// pass went stale (passMoved), its joined head and the head its pull request moved to (Moved); else no
// read can serve it (unreadable): its passed head, marked as having no run in this generation
// (Unread).
func lackingWhy(s State, t, u Task) FailedInput {
	if readLacksInput(s, t) {
		return FailedInput{Task: t.ID, Place: t.At, Input: t.ID, Head: u.JoinedHead, Lacking: lackingInputs(s, t)}
	}
	if passMoved(s, t) {
		return FailedInput{Task: t.ID, Place: t.At, Input: t.ID, Head: u.JoinedHead, Moved: t.PullHead}
	}
	return FailedInput{Task: t.ID, Place: t.At, Input: t.ID, Head: u.PassedHead, Unread: true}
}

// forwardWaits is the head at which a pass of t waits for the read of whether only merges of main lead
// from it to the head t's open pull request holds (forwardDue), and whether one does: on a plan that
// attests, in a tree that does not linger, of a task whose work is not on main, its joined head where
// it passed or waits at its merge's gate (the gate reads it, passedHeadCurrent), and its review's
// approved head where it waits for its attestation at a review (the settle reads it,
// settleAttestations).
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

// returnLacking is the settle's last pass: each task of the state the pass begins with that the pass
// returns (returnsLacking) goes back to its last implementation step (returnInput): it runs again, its
// Pass raised, and its start, the ordinary start of that step, is owed or held carrying its own head as
// the one that failed, so its implementer brings the input in, or makes the head the current
// generation can read; a task that merges reaches the merge's gate again only through a read of its
// new head. Each task it can rejoin (rejoinsUnread) goes back to its first attesting place through
// rejoinAttester: a new join is asked, and its own step runs again. A task whose own pull request
// merged to main stays: it stands as on main and holds no task, or stands as merged at the merge's
// gate. While a task of the state the pass begins with verifies (aTaskVerifies), returnInput holds
// each eligible return and rejoinAttester holds each eligible rejoin, so each stays where it stands;
// a passed task or one waiting for its attestation records the verifying it waits for
// (waitVerifying). Once none verifies, releaseVerifying restores its wait, and the last pass returns
// or rejoins it if it is still eligible. A task selected for neither return nor rejoin, including one
// with no line to rejoin, whose pass waits for the read of whether only merges of main lead from its
// head to its pull request's head (forwardWaits) has that read asked once per step (readForward).
//
// Obligations (C5): it opens what each return's entry opens (the step obligation of the task it
// owes, or the start obligation of a busy agent's held start) and withdraws what that entry
// supersedes; a rejoin withdraws the task's owed tasks as entry superseded and opens nothing; a read
// or a wait for a verifying opens, closes and withdraws nothing.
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
		if WaitsAtMergeGate(t) && passMoved(s0, t) && !readLacksInput(s0, t) && !unreadable(s0, t) {
			st.startGateReruns(ii)
			continue
		}
		if place := lastImplementation(u); returnsLacking(s0, t) && place != 0 {
			st.returnInput(ii, place, lackingWhy(s0, t, u), Handoff{}, "")
		} else if rejoinsUnread(s0, t) && len(u.Line) > 0 {
			st.rejoinAttester(ii, false)
		} else if head, due := forwardWaits(s0, t); due {
			st.readForward(t, head)
		}
	}
}

// A head move alone is not a failed step. Once the prior read clears the input
// gate, move to the merge with the new head still held by its stale-step queue.
func (st *stepping) startGateReruns(ti int) {
	t := st.s.Tasks[ti]
	pr := st.s.PullRequest
	if pr.Task != t.ID || pr.State != PullRequestOpen || pr.Head != t.PullHead ||
		aTaskVerifies(st.s.Tasks) || !inputsDone(st.s.Tasks, t) || !joinedCurrent(st.s.Tasks, t) ||
		!taskAttested(st.s, t.ID) || !containsAttestationHeads(st.s, t) {
		return
	}
	for _, other := range st.s.Tasks {
		if other.ID != t.ID && !inputDone(other) {
			return
		}
	}
	stale := staleMergePlaces(st.s, t, true)
	if len(stale) == 0 {
		return
	}
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At }, core.NoLongerWanted)
	t = st.replacedWorkHead(t, pr.Head, stale, true)
	t.At, t.Wait = t.At+1, ""
	t.Reruns, t.RerunWhy = stale, "new work arrived before the merge"
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.enter(t, false, Handoff{}, "", Notice{})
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
//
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
	step, before := stepAt(t, t.At-1)
	if !before {
		return Handoff{}
	}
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
// over, but for the run starting again at its own entry (starting.Entry not 0, of starting's Task,
// Place, Role and Entry: the engine's startAgainAt): the new run carries that entry, so the task owed
// for it stays owed; it opens and closes none.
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
// stands in no step at r's place (stepStanding) and r is not the run of the stale step that runs
// again in place while the task stands at its merge (its first rerun place; CHECK's S3OnMain finding
// of 2026-12-20 11:25Z), or, where it does stand there, while the issue's tree lingers, unless that
// step is the task's merge and that merge can still land in the linger (MergeCannotLand false, the
// engine's mergeCanLand). The linger rule of the other members of the tree stays the engine's.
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
	if rerunWaits(t, r.Place) {
		return s.Lingers && (standing(t) != Merging || s.MergeCannotLand)
	}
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
		t.State, t.RetroHeldMovedBack = TaskRunning, false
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
