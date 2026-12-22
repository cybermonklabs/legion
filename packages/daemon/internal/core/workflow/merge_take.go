package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// S5 (INFRA-3570): the core decides the take of a merge GitHub already made, of the pull request the
// task's own run selected, at each door that can reach it: the move into merging (enterReady), the
// engine's observation of the merge (merge, merge_batch) and the core's recheck of a task at its
// merge place (merge_recheck). It also orders the early own merge notice and the implementing gate
// of an own merge observed while its task stands outside its merge, and makes the issue-final
// decision of an issue none of whose tasks stands at its merge (merge_final).

// pullRequestStep is Step at a pull_request event: the implementing gate's own event (Cause ""), or
// the decision of a merge cause.
func pullRequestStep(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	switch p.Cause {
	case CauseMerge, CauseMergeBatch, CauseMergeBatchRound:
		return mergeObserved(s, at, p)
	case CauseMergeRecheck:
		return mergeRecheck(s, at, p)
	case CauseMergeEntry:
		return mergeEntry(s, at, p)
	case CauseMergeFinal:
		return issueFinal(s, at)
	}
	return pullRequestEvent(s, at, p)
}

// selectedPull is the pull request t's merge reads: the selection of the run at t's present place
// where the loader knows it (DepartingPull, its recorded absence among them), else t's own
// branch-ranked pull request. A move into merging carries the departing run's selection; a task
// standing at its merge reads its merge run's.
func selectedPull(t Task) MergeEntryPull {
	if t.DepartingPull.Known {
		return t.DepartingPull
	}
	return MergeEntryPull{Key: PullRequestKey{Repo: t.PullRepo, Number: t.PullNumber}, State: t.PullState,
		MergedIntoIssueBase: t.PullMergedIntoIssueBase}
}

// mergedToMain says whether m names a pull request, by a repository and a positive number, merged to
// main: merged, and not into another issue's branch.
func (m MergeEntryPull) mergedToMain() bool {
	return m.Key.Repo != "" && m.Key.Number > 0 && m.State == PullRequestMerged && !m.MergedIntoIssueBase
}

// mergePlaceOf is t's merge step where t stands at it: running there, or held there for a cause other
// than its children (a stopped worker, a failed claim). A parent held before its retro, a hold at no
// known place and a task verifying or done stand at no merge place.
func mergePlaceOf(t Task) (LineStep, bool) {
	step, ok := stepAt(t, t.At)
	return step, ok && step.Phase == Merging && (t.State == TaskRunning || t.State == TaskHeld)
}

// standAtMerge decides, for the task at ti standing at its merge step, the merge its run selected:
// takeStanding where takesMergeAtMove; else, where CloseHeld holds the close of a selected merge to
// main, tell_close_holds has the runner tell the owner what holds it, and the task keeps that merge
// as its witness that its work is on main (keepWitness) without taking it, so no move back returns
// it while the hold stands (R7, R12); the take still comes once the hold clears.
func (st *stepping) standAtMerge(ti int, step LineStep) {
	t := st.s.Tasks[ti]
	merge := selectedPull(t)
	switch {
	case takesMergeAtMove(st.s, t):
		st.takeStanding(ti, step)
	case st.s.CloseHeld && merge.mergedToMain():
		st.emit(Effect{Kind: EffectTellCloseHolds, Merge: merge.Key})
		st.keepWitness(ti, merge.Key)
	}
}

// takeStanding takes, at the merge step where the task at ti already stands, the merge its run
// selected: the merger's task still owed there is withdrawn as its run's end, and take_merge names
// the step (its task, place, role and the claim the line gives it), as the take at the move into
// the merge does; the runner ends the run that stands there itself. It raises no entry and starts
// nothing.
func (st *stepping) takeStanding(ti int, step LineStep) {
	t := st.s.Tasks[ti]
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At && o.Role == step.Role }, core.RunEnd)
	st.takeMerge(st.s.Tasks[ti], step, StepRecord{Task: t.ID, Place: t.At, Role: step.Role, Claim: claimOf(st.s, t, t.At)}, selectedPull(t).Key,
		Notice{})
}

// mergeObserved is Step at the engine's observation of a merge: merge outside a batch, merge_batch at
// a batch's trigger, merge_batch_round at its flush. Where the event's task stands at its merge
// place, only the merge of the pull request its merge run selected, matched by repository and
// number, is decided there (standAtMerge), with no notice or gate; any other is no
// observation of that task's merge. Elsewhere the merge is an early one (earlyOwnMerge).
func mergeObserved(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if ti, found := taskIndex(s.Tasks, p.Task); found && p.Cause != CauseMergeBatchRound {
		if step, standsAt := mergePlaceOf(s.Tasks[ti]); standsAt {
			st := &stepping{s: s, at: at}
			if selectedPull(s.Tasks[ti]).Key == (PullRequestKey{Repo: p.PullRequest.Repo, Number: p.PullRequest.Number}) {
				st.standAtMerge(ti, step)
			}
			return st.s, st.effects
		}
	}
	return earlyOwnMerge(s, at, p)
}

// mergeRecheck is Step at the core's recheck of the event's task at its merge place (merge_recheck):
// the merge its merge run selected, whatever pull request the event carries, decided as an
// observation of it would be (standAtMerge). A task at no merge place is not rechecked. A recheck
// has no implementing gate or notice. The event's task is the task rechecked, task "" of a run with
// no plan rows among them; the issue-final decision is merge_final's (issueFinal).
func mergeRecheck(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	st := &stepping{s: s, at: at}
	if ti, found := taskIndex(s.Tasks, p.Task); found {
		if step, standsAt := mergePlaceOf(s.Tasks[ti]); standsAt {
			st.standAtMerge(ti, step)
		}
	}
	return st.s, st.effects
}

// issueFinal is Step at the issue-final decision (merge_final), which the engine asks where no merge
// candidate remains (s5-plan.md:74,103): no take is left to move the issue, since each selected task
// that merged took its merge early, and the last unfinished one was cancelled. It decides as
// issueFinalDecision does. No state changes: the runner writes the issue's own state, which the next
// load reads.
func issueFinal(s State, at core.Time) (State, []Effect) {
	st := &stepping{s: s, at: at}
	st.issueFinalDecision()
	return st.s, st.effects
}

// issueFinalDecision moves the issue into verifying with no take where its last task is done: the
// issue has no own state, no task verifies yet, every task of its plan is done (isDone: a task at
// its merge, any other unfinished one, and a task that passed its steps but still waits for its
// attestation or ancestry check hold it, R24), and a task took its merge at its merge place on this
// generation (tookMergeAtMergePlace): enter_verifying names the last such task in plan order, the
// task the verifying stands over, with no take, merger, check or taken merge of its own. Where
// CloseHeld holds that move, merge_waiting says so, and nothing more. Anything else decides nothing.
// The issue-final decision (issueFinal) asks it, and so do the settle that makes a task done
// (finishAttested) and the move that makes its task done (moveOn), so the issue moves when its last
// task becomes done with no other merge; within one step it decides once, so a step whose routes
// each ask it emits its move once. It reads each task by its state, never by its id, so task "" of a
// run with no plan rows counts as any other task.
func (st *stepping) issueFinalDecision() {
	if slices.ContainsFunc(st.effects, func(e Effect) bool { return e.Kind == EffectEnterVerifying || e.Kind == EffectMergeWaiting }) {
		return
	}
	over, took := "", false
	for _, t := range st.s.Tasks {
		if tookMergeAtMergePlace(t) {
			over, took = t.ID, true
		}
	}
	finished := !slices.ContainsFunc(st.s.Tasks, func(t Task) bool { return !isDone(t) })
	verifies := slices.ContainsFunc(st.s.Tasks, func(t Task) bool { return t.State == TaskVerifying })
	switch {
	case st.s.OwnState != "" || verifies || !took || !finished:
	case st.s.CloseHeld:
		st.emit(Effect{Kind: EffectMergeWaiting})
	default:
		st.emit(Effect{Kind: EffectEnterVerifying, Step: StepRecord{Task: over}})
	}
}

// tookMergeAtMergePlace says whether t took its merge at its merge place: t stands done at a merge
// step of its line, where only the end of that step finishes a task (the take of its merge,
// takeMerge, or its merger's completion), and holds the merge as TakenMerge. TakenMerge alone is
// t's witness that its work is on main, which a hold ended on main (applyOnMain) or an early own
// merge (earlyOwnMerge) keeps wherever t stands, a line with no merge step among them, so it never
// says by itself that t's merge step ran.
func tookMergeAtMergePlace(t Task) bool {
	step, ok := stepAt(t, t.At)
	return isDone(t) && ok && step.Phase == Merging && takenOwnMerge(t)
}

// mergeEntry is Step at the engine's handed merge entry (merge_entry): right after its own move wrote
// the event's task into its merge place, no merger started there, the engine hands the core the pull
// request that move selected, the zero pull request for a known absence. That row becomes the task's
// selection (DepartingPull, Known: a handed entry supplies its previously selected row), decided as a
// recheck decides (standAtMerge). Where the core takes nothing, the engine starts the merger.
func mergeEntry(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	st := &stepping{s: s, at: at}
	if ti, found := taskIndex(s.Tasks, p.Task); found {
		if step, standsAt := mergePlaceOf(s.Tasks[ti]); standsAt {
			t := st.s.Tasks[ti]
			pr := p.PullRequest
			t.DepartingPull = MergeEntryPull{Known: true, Key: PullRequestKey{Repo: pr.Repo, Number: pr.Number}, State: pr.State,
				MergedIntoIssueBase: pr.MergedIntoIssueBase}
			st.s.Tasks = putTask(st.s.Tasks, ti, t)
			st.standAtMerge(ti, step)
		}
	}
	return st.s, st.effects
}

// earlyOwnMerge is the merge to main of the task's own pull request (the one the gate selected,
// State.PullRequest, by repository and number) observed while the task stands outside its merge
// place, done among them. Outside a batch (merge) it applies the implementing gate (pullRequestEvent,
// which moves a held implementation on), then tells the owner (pr-merged, naming MergeNoticePhase,
// the phase before the gate). At a batch's trigger (merge_batch) it only tells; the batch's flush
// (merge_batch_round) applies the gate and tells nothing. At each of them a task that stood outside
// its merge place keeps that merge as its witness that its work is on main (keepWitness), so a
// later fail or move back never returns it (R7, R12); a task at its merge place keeps only the merge
// it takes there (standAtMerge). A merge into another issue's branch tells nothing and keeps no
// witness: outside a batch it reaches the implementing gate alone.
func earlyOwnMerge(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	ti, found := taskIndex(s.Tasks, p.Task)
	pr := p.PullRequest
	if !found || pr.Repo == "" || pr.Number <= 0 || pr.State != PullRequestMerged || !s.OwnsPullRequest(pr) {
		return s, nil
	}
	if pr.MergedIntoIssueBase {
		if p.Cause == CauseMerge {
			return pullRequestEvent(s, at, p)
		}
		return s, nil
	}
	t := s.Tasks[ti]
	st := &stepping{s: s, at: at}
	if p.Cause != CauseMergeBatch {
		st.s, st.effects = pullRequestEvent(s, at, p)
	}
	if _, atMerge := mergePlaceOf(t); !atMerge {
		st.keepWitness(ti, PullRequestKey{Repo: pr.Repo, Number: pr.Number})
	}
	if p.Cause != CauseMergeBatchRound {
		st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: s.Owner, Kind: NoticePullRequestMerged, Task: t.ID, Role: Architect,
			Why: earlyMergeWords(pr, s.Issue, t.ID, t.MergeNoticePhase)}})
	}
	return st.s, st.effects
}
