package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Step applies one event to one issue's state: the rules of the package documentation, in order.
func Step(s State, e Event) (State, []Effect) {
	switch e.Kind {
	case EventReport:
		return report(s, e.At, e.Report)
	case EventDelivered:
		st := &stepping{s: s}
		st.closeOwed(func(o Owed) bool { return o.Effect == e.Effect }, core.Delivered)
		return st.s, st.effects
	case EventPullRequest:
		return pullRequestStep(s, e.At, e.PullRequest)
	case EventAgentAvailable:
		return agentAvailable(s, e.At, e.AgentGeneration, nil)
	case EventAwaitAgent:
		return awaitAgent(s, e.At, e.AgentStart)
	case EventSettle:
		return settle(s, e.At)
	case EventSettleStart:
		return settleStart(s, e.At, e.Starting)
	case EventBackward:
		return backward(s, e.At, e.Backward)
	case EventRetry:
		return retry(s, e.At, e.Retry)
	case EventWorkerLost:
		return workerLost(s, e.At, e.WorkerLost)
	case EventWorkPoint:
		if e.Point.Kind == "start" {
			return agentAvailable(s, e.At, s.Generation, &e.Point)
		}
	case EventSignOff:
		return signOff(s, e.At, e.SignOffTask)
	}
	return s, nil
}

// stepping is one step under way: the state it writes, the effects it has emitted, each with the id
// it minted from the state, and the time of its event.
type stepping struct {
	s       State
	effects []Effect
	at      core.Time
}

func (st *stepping) emit(e Effect) core.EffectID {
	st.s.LastEffect++
	e.ID = st.s.LastEffect
	st.effects = append(st.effects, e)
	return e.ID
}

func (st *stepping) refuse(status int64, code, words string) (State, []Effect) {
	st.emit(Effect{Kind: EffectRefuse, Refuse: Refusal{Status: status, Code: code, Words: words}})
	return st.s, st.effects
}

func (st *stepping) refuseSpent(r Report, code, words string) (State, []Effect) {
	st.spend(r)
	return st.refuse(409, code, words)
}

func (st *stepping) spend(r Report) {
	st.s.Applied = putApplied(st.s.Applied, Applied{Key: r.Key, Report: r.Body})
}

func report(s State, at core.Time, r Report) (State, []Effect) {
	st := &stepping{s: s, at: at}
	if r.ReturnTo < 0 {
		return st.refuse(400, "INVALID_RETURN_TO", invalidReturnToWords(r.ReturnTo))
	}
	if r.Serving == 0 {
		if ti, found := taskIndex(s.Tasks, r.Task); found {
			return st.servesNoRun(s.Tasks[ti], r)
		}
	} else if r.Serving != s.Generation || r.Generation != s.Generation {
		reported := r.Serving
		if reported == s.Generation {
			reported = r.Generation
		}
		return st.refuseSpent(r, "HANDOFF_STALE_GENERATION", staleGenerationWords(s.Issue, s.Generation, reported))
	}
	if r.Role == Architect {
		return st.refuseSpent(r, "ACCEPTANCE_IS_SIGN_OFF", signOffWords(s.Issue))
	}
	if run, ok := exactAuxiliaryRun(s, r); ok {
		if run.Task != r.Task {
			return st.refuse(409, "HANDOFF_NOT_CURRENT_STEP", "the extra attestation belongs to another task")
		}
		return st.completeAuxiliary(run, r)
	}
	site, found := ReportSiteOf(s, r)
	if !found {
		return st.refuseSpent(r, "HANDOFF_NOT_CURRENT_PHASE", noStepOfPlanWords(r.Role, s.Issue))
	}
	ti := site.Task
	t := s.Tasks[ti]
	if r.Role == Merger && auxiliaryPending(s, t.ID, 0) {
		return st.refuse(409, "ATTESTATION_WAITING", attestationWaitingWords)
	}
	if t.State == TaskPassed {
		return st.refuseSpent(r, "HANDOFF_NOT_CURRENT_PHASE", passedWords(t.ID, s.Issue))
	}
	stands := standing(t)
	place, row, entry, ran := site.Place, site.Row, site.Entry, site.Ran
	// A run of the role can start between the route's read of r and this step, so where t gives the
	// role no place the worker and the entry are checked against the role's newest run as the step
	// reads the runs. The row and run r completes stay t's own, so no other task's row is written.
	checked := entry
	if place == 0 {
		checked, _ = roleEntryRun(s.Runs, r.Role)
	}
	worker := checked.Claim
	if _, ok := stepAt(t, place); ok && !ran {
		worker = claimOf(s, t, place)
	}
	if t.ID != "" && worker != "" && r.Claim != "" && r.Claim != worker {
		return st.refuse(409, "HANDOFF_NOT_THE_STEPS_WORKER", notTheStepsWorkerWords(r.Claim, r.Role, s.Issue, worker))
	}
	// A report read against a run whose entry is below a start the core owes the task at that place
	// and role is of a superseded run: for example, a start can be refused for an unlisted model
	// before it opens a run. The old report is refused, unspent.
	if superseding := supersedingEntry(s.Owed, t.ID, place, r.Role, checked.Entry); Superseded(superseding, checked.Entry) {
		return st.refuse(409, "HANDOFF_RUN_SUPERSEDED", runSupersededWords(s.Issue, r.Role, stands, checked.Entry, superseding))
	}
	if r.Entry != 0 && checked.Entry != 0 && r.Entry != checked.Entry {
		switch {
		case !runsAt(s, stands, r.Role):
			return st.refuse(409, "HANDOFF_NOT_CURRENT_PHASE", notCurrentPhaseWords(r.Role, stands, s.Issue))
		case r.Entry > checked.Entry:
			return st.refuse(409, "HANDOFF_STALE_ENTRY", unraisedEntryWords(s.Issue, r.Role, stands, checked.Entry, r.Entry))
		}
		word, _ := handoffOf(stands)
		if clause := behindClause(word != "", r.Commit, s.PullRequest.Head, checked.MovedBack); clause != "" {
			if runsFreeAt(s.Tasks, checked.Task, checked.Place) {
				step, _ := stepAt(t, checked.Place)
				owe := Owe{Claim: r.Claim, Role: checked.Role, Task: checked.Task, Place: checked.Place, Phase: step.Phase, Entry: checked.Entry, MovedBack: checked.MovedBack}
				if owes(s.Owed, r.Claim, checked) {
					owe.Resent = true
					st.emit(Effect{Kind: EffectOweEntry, Owe: owe})
				} else {
					st.owe(Effect{Kind: EffectOweEntry, Owe: owe})
				}
			}
			return st.refuse(409, "HANDOFF_STALE_ENTRY", staleEntryWords(s.Issue, r.Role, stands, checked.Entry, r.Entry, clause))
		}
	}
	reported := reportedPhase(s, r, stands)
	// Phase alone would also read as current a report of another place of t whose phase is t's, or one
	// another task running r.Role makes current, so past this rule a report of t's phase is of t's
	// active place and of t's own current run there.
	if reported == stands && !reportPlaced(s, t, place, r) {
		return st.refuse(409, "HANDOFF_NOT_CURRENT_STEP", notCurrentStepWords(r.Role, t.ID, s.Issue, t.At, stands))
	}
	current := reported == stands
	if !current && !leftItsPhase(s, t, row, entry, r) {
		return st.refuseSpent(r, "HANDOFF_NOT_CURRENT_PHASE", notCurrentPhaseWords(r.Role, stands, s.Issue))
	}
	// A late report can resolve to a row on another task. Check the place of the row
	// that would be completed: only a sign-off can complete an acceptance there.
	rowTask, rowTaskKnown := ti, true
	if row.Task != t.ID {
		rowTask, rowTaskKnown = taskIndex(s.Tasks, row.Task)
	}
	if rowTaskKnown {
		if rowStep, ok := stepAt(s.Tasks[rowTask], row.Place); ok && rowStep.Phase == Accepting {
			return st.refuseSpent(r, "ACCEPTANCE_IS_SIGN_OFF", signOffWords(s.Issue))
		}
	}
	if s.Lingers {
		return st.refuseSpent(r, "TREE_LINGERING", lingeringWords(s.Tree, r.Role, reported, s.Issue))
	}
	if r.ReturnTo > 0 {
		if words := returnRefusal(s.Issue, t, place, reported, r.ReturnTo); words != "" {
			return st.refuseSpent(r, "RETURN_REFUSED", words)
		}
	}
	if words, fenced := mergedForwardRefusal(s, t, r, reported, current); fenced {
		return st.refuseSpent(r, "HANDOFF_HEAD_MERGED_FORWARD", words)
	}
	lateReview := current && lateReviewReport(s, t, row, entry, r)
	kept, code, words := attestationOf(s, t, row, entry, r, current, lateReview)
	if code != "" {
		if (code == "ATTESTATION_STALE_READ" || code == "ATTESTATION_OLD_HEAD") && staleListedJoin(s, t) {
			if _, ready := joinInputs(s.Tasks, t); ready {
				st.rejoinAttester(ti, false)
			}
		}
		return st.refuse(409, code, words)
	}
	word, writer := handoffOf(reported)
	takes := word != "" && writer == r.Role
	if takes && r.Body == "" {
		return st.refuse(400, "HANDOFF_REPORT_REQUIRED", reportRequiredWords(r.Role, reported, s.Issue, word))
	}
	if !takes && r.Body != "" {
		return st.refuse(400, "HANDOFF_REPORT_UNEXPECTED", reportUnexpectedWords(r.Role, reported, s.Issue))
	}
	endsRetro := current && stands == Retro

	before := reviewRound(s, t, row, at)
	row.Reviews = reviewHistory(s, t, row)
	st.spend(r)
	row.Claim, row.Commit, row.Verdict, row.Summary = r.Claim, r.Commit, r.Verdict, r.Summary
	row.Record, row.Version, row.Report, row.Session = r.Record, r.Version, r.Body, r.Session
	row.Completed, row.FailedTasks = at, slices.Clone(r.FailedTasks)
	if endsRetro {
		row.Rating, row.Reason = r.Rating, r.Reason
	}
	deferred := current && technicalReadOwed(s, t, row)
	if deferred {
		row.Decision.Deferred = deferredStuck(s.PullRequest, row)
	}
	st.s.Rows = putRow(st.s.Rows, row)
	st.s.MovedAt = at
	st.closeOwed(func(o Owed) bool {
		return o.Task == entry.Task && o.Place == entry.Place && o.Role == r.Role && o.Entry == entry.Entry
	}, core.Advanced)
	if current && s.Attests {
		st.keepAttestations(ti, r, kept)
	}
	if !current {
		if r.Role == Merger && (stands == Verifying || stands == Done) && owesMerger(s, t.ID) {
			st.mergerCompleted(t, r, entry)
		}
		if row.Record != "" {
			st.emit(Effect{Kind: EffectReportStep, Step: StepRecord{Task: entry.Task, Place: entry.Place, Role: r.Role, Claim: row.Claim,
				Entry: entry.Entry, Record: row.Record}})
		}
		st.settleAttestations()
		return st.s, st.effects
	}
	if !takes {
		word = ""
	}
	carried := Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
		Verdict: row.Verdict, Summary: row.Summary, Body: row.Report, Record: row.Record}
	if lateReview {
		run, _ := reportedRun(s, r)
		st.tellLateReview(ti, run.Entry, carried, row)
		if row.Record != "" {
			st.emit(Effect{Kind: EffectReportStep, Step: StepRecord{Task: entry.Task, Place: entry.Place, Role: r.Role, Claim: row.Claim,
				Entry: entry.Entry, Record: row.Record}})
		}
		st.settleAttestations()
		return st.s, st.effects
	}
	ended, worked := endingOf(s, t, stands, row, entry)
	pr := s.PullRequest
	switch {
	case stands == Planning || stands == Retro:
		st.moveOn(ti, carried, ended, worked)
	case implementationCompletion(t, stands, r.Verdict):
		switch {
		case pr.State == PullRequestOpen && pr.Head != r.Commit:
			// The record can be ahead of the route's read. Then the next read raises no event
			// to tell the worker why the step is still held.
			st.tellPullRequestAtAnotherHead(t, stands, row, pr, r.GitHubUnread)
		case appliesImplementation(pr):
			st.moveOn(ti, carried, ended, worked)
		}
	case stands == Testing || stands == StepPhase:
		if stands == StepPhase {
			st.s.Rows = putRow(st.s.Rows, reviewedHead(row, entry, r))
		}
		switch r.Verdict {
		case VerdictPass:
			st.moveOn(ti, carried, ended, worked)
		case VerdictFail:
			st.returnWork(ti, r.ReturnTo, carried, "", ended, worked)
		}
	case stands == Reviewing:
		st.settleRound(ti, row, before, at, carried, ended, worked)
	}
	if stands == Retro && r.Rating != 0 {
		st.emit(Effect{Kind: EffectRateRetro, Step: StepRecord{Task: t.ID, Place: t.At, Role: worked.Role, Claim: row.Claim,
			Entry: entry.Entry, Rating: r.Rating, Reason: r.Reason}})
	}
	if deferred {
		st.emit(Effect{Kind: EffectReadMergeState, Read: PullRequestKey{Repo: pr.Repo, Number: pr.Number}})
	}
	st.settleAttestations()
	return st.s, st.effects
}

// endingOf is what a move of t out of the step it stands at, stands, tells and writes: the
// phase-finished notice of the step to the owner, and the end of the step's run (entry), from row,
// the step's completion.
func endingOf(s State, t Task, stands Phase, row Row, entry Run) (Notice, StepRecord) {
	ending, _ := stepAt(t, t.At)
	ended := Notice{To: s.Owner, Kind: NoticePhaseFinished, Task: t.ID, Place: t.At, Role: ending.Role, Phase: stands,
		Summary: row.Summary, Verdict: row.Verdict}
	// A review decision ends its step at the head the decision names, over the commit the completion
	// reported and over the pull request's head then (the engine's reviewedCommitOf).
	endCommit := row.Commit
	if stands == Reviewing && row.Decision.State != "" {
		endCommit = row.Decision.Head
	}
	return ended, StepRecord{Task: t.ID, Place: t.At, Role: ending.Role, Claim: row.Claim, Entry: entry.Entry,
		Record: row.Record, Commit: endCommit}
}

// moveOn moves the task at index ti to its next place and enters it, or finishes the task past its
// last place, telling the owner the step it left finished (ended), and ends that step's run as
// worked says: passed, unless the caller named another Result. On an attesting plan a pass the
// merge's gate holds moves and tells nothing,
// and ends its run where the task was not already waiting for attestation (passAttested, the
// engine's waitAttestation). A task that moves on, or finishes, leaves its place: each start still
// owed to it there is mooted, no longer wanted, before the move writes it, so no obligation
// not attested, or a task that merges) may be the last that kept the issue running, and no settle
// pass makes it done, so the move judges the issue's final move (issueFinalDecision) once its own
// step ended. A new pass of the last implementation step of a task that was sent back before
// (Pass above 0), on an attesting plan, rejoins each attester of the task that stands at or past
// its first attesting step (rejoinAttestersOf), also where the merge's gate holds the pass; the
// release of a pass that waited for its attestation is no new pass and rejoins nothing.
func (st *stepping) moveOn(ti int, carried Handoff, ended Notice, worked StepRecord) {
	if worked.Result == "" {
		worked.Result = ResultPassed
	}
	before := st.s.Tasks[ti]
	if !before.ValidAttestationReplay() {
		return
	}
	waited := before.Wait == WaitAttestation
	again := st.s.Attests && !waited && passesImplementationAgain(before)
	if st.passAttested(ti) {
		if !waited {
			if again {
				st.rejoinAttestersOf(st.s.Tasks[ti].ID)
			}
			st.emit(Effect{Kind: EffectEndStep, Step: worked})
		}
		return
	}
	t := st.s.Tasks[ti]
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At }, core.NoLongerWanted)
	next, restoring := fallbackReplayNext(st.s, t)
	if restoring {
		t.At, t.AttestationReplayPlace = next, 0
		if Merges(t) {
			t.Wait = WaitAttestation
		} else {
			t.State = TaskPassed
		}
		st.forgetRunningAgent(t.ID)
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		st.tellEnded(ended)
	} else if next > int64(len(t.Line)) {
		t.State = doneState(st.s, t)
		st.forgetRunningAgent(t.ID)
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		st.tellEnded(ended)
		if t.State == TaskDone {
			if again {
				st.rejoinAttestersOf(t.ID)
			}
			st.emit(Effect{Kind: EffectEndStep, Step: worked})
			st.issueFinalDecision()
			return
		}
	} else {
		t.At = next
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		if retriesListedInput(st.s, t, t.Line[t.At-1].Role) {
			st.waitAttestation(ti)
			st.tellEnded(ended)
		} else {
			st.enter(t, false, carried, "", ended)
		}
	}
	if again && !restoring {
		st.rejoinAttestersOf(t.ID)
	}
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
}

// passesImplementationAgain says whether a pass of t where it stands is a new pass of its last
// implementation step after t was sent back (Pass counts each return and rejoin of t): its
// attesters read an earlier pass. It keys on the task's step and count alone, no head.
func passesImplementationAgain(t Task) bool {
	return t.Pass > 0 && t.At != 0 && t.At == lastImplementation(t)
}

// returnWork sends the work of the task at index ti back to the place returnPlace names, with
// reason for its task, telling the owner the step it left finished (ended), and ends that step's run
// failed, returning to that place (worked). A task's failed attestation can also return other
// tasks (returnAttested). If it failed only that other work, its own run ends without returning to
// another place, and it waits at its attestation step. The record counts review rounds.
//
// returnPlace always names a place, t.At or one before it, since a fail is a report of a step its
// task stands at; returnWork keeps target != 0 as a precondition it does not reach. A return to
// another place than the task's leaves its place: each start still owed to it there is mooted, no
// longer wanted; a return to its own place, the step run again, leaves nothing, and its entry
// withdraws the start owed there as any entry does.
func (st *stepping) returnWork(ti int, returnTo int64, carried Handoff, reason string, ended Notice, worked StepRecord) {
	waited := st.s.Tasks[ti].Wait == WaitAttestation
	if st.returnAttested(ti, carried) {
		if !waited {
			worked.Result = ResultFailed
			st.emit(Effect{Kind: EffectEndStep, Step: worked})
		}
		return
	}
	t := st.s.Tasks[ti]
	target := returnPlace(t, returnTo)
	if target == 0 {
		return
	}
	if target != t.At {
		st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At }, core.NoLongerWanted)
	}
	// A return leaves its step's wait behind, as passAttested does for a move on; otherwise the
	// settle pass would see WaitAttestation still set and move the returned task on a second time,
	// owing it at the place it just left.
	t.Wait = ""
	t.AttestationReplayPlace = 0
	worked.Result, worked.ReturnedTo = ResultFailed, target
	t.At, t.Pass = target, t.Pass+1
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.enter(t, true, carried, reason, ended)
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
}

func returnPlace(t Task, returnTo int64) int64 {
	if returnTo > 0 {
		return returnTo
	}
	if target := returnTarget(t); target != 0 {
		return target
	}
	return t.At
}

// enter starts t's step at the place it stands at, where the move holds no start there (holdsStart):
// a new entry of its role, given, its row's last completion cleared, an older entry's task still
// owed there withdrawn, its task owed with the report it follows and the move's reason, and the
// owner told of the step the move ended (ended). The owner's acceptance raises no entry and is owed
// no task: its run is kept, and the phase-finished notice of the move hands the architect the
// acceptance. A sign-off is of one visit: the entry into the acceptance clears the completion of
// each row of that place and role, a sign-off of an earlier visit, whether or not the move holds
// the start, so no settle reads it as this visit's (SignedOff). It clears every row of that key, as
// rejoinedRow's round does, so it reads no order of the rows.
func (st *stepping) enter(t Task, movedBack bool, carried Handoff, reason string, ended Notice) {
	st.enterFresh(t, movedBack, carried, reason, ended, false)
}

// enterFresh is enter whose start is fresh where fresh (Owe.Fresh): the retry of a step no run has
// entered owes the step's start as enter does, in a session of its own where the retry asks for one
// (retryJudge). Every move enters with fresh false.
func (st *stepping) enterFresh(t Task, movedBack bool, carried Handoff, reason string, ended Notice, fresh bool) {
	st.forgetRunningAgent(t.ID)
	if step := t.Line[t.At-1]; step.Phase == Accepting {
		cloned := false
		for i, row := range st.s.Rows {
			if row.Task == t.ID && row.Place == t.At && row.Role == step.Role && row.Completed != 0 {
				if !cloned {
					st.s.Rows, cloned = slices.Clone(st.s.Rows), true
				}
				st.s.Rows[i].Completed = 0
			}
		}
	}
	if st.holdsStart(t, movedBack, carried, reason, ended) {
		st.rememberHeldRetroAgent(t.ID)
		return
	}
	// holdsStart may reset the task (it empties RetroHeldTold as a new retro run begins); keep that
	// result for the busy wait and the ready entry below, rather than the task the move passed in.
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	t = st.s.Tasks[ti]
	step := t.Line[t.At-1]
	claim := claimOf(st.s, t, t.At)
	if step.Phase == Accepting {
		st.s.Runs = putRun(st.s.Runs, Run{Task: t.ID, Place: t.At, Role: step.Role, Claim: claim})
		st.tellEnded(ended)
		return
	}
	if agentBusy(st.s, t, step, claim) {
		if row, stands := enteredRow(st.s, t, step); stands {
			st.s.Rows = putRow(st.s.Rows, row)
		}
		st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At && o.Role == step.Role }, core.EntrySuperseded)
		st.waitAgent(t, step, Owe{Claim: claim, MovedBack: movedBack, Report: carried, Reason: reason, Fresh: fresh}, st.at)
		st.tellEnded(ended)
		return
	}
	st.enterReady(t, step, claim, movedBack, carried, reason, ended, false, FailedInput{}, fresh)
}

// enterReady raises the entry only after the start's holds and agent wait have cleared. fresh is the
// Fresh of the held start a release owes (agentAvailable, awaitAgent): a start held fresh is owed
// fresh; every move's own entry passes false.
func (st *stepping) enterReady(t Task, step LineStep, claim string, movedBack bool, carried Handoff, reason string, ended Notice, fromAgent bool, failed FailedInput, fresh bool) {
	if !fromAgent {
		st.mootAgentTask(t.ID, core.EntrySuperseded)
	}
	if !fromAgent {
		if row, stands := enteredRow(st.s, t, step); stands {
			st.s.Rows = putRow(st.s.Rows, row)
		}
	} else if step.Role == Reviewer {
		// A person's decision made during the wait stands; an app review does not.
		if row, stands := rowOf(st.s.Rows, t.ID, t.At, step.Role); stands && !row.Decision.Person && row.Decision.State != "" {
			row.Decision = ReviewDecision{}
			st.s.Rows = putRow(st.s.Rows, row)
		}
	}
	st.mootOwed(func(o Owed) bool { return !o.Auxiliary && o.Task == t.ID && o.Place == t.At && o.Role == step.Role }, core.EntrySuperseded)
	// S5: a merge enters on the pull request its task's departing run selected (selectedPull), which
	// the take and the told hold name; the merger's start reads its own selection on the record.
	var merge MergeEntryPull
	if step.Phase == Merging {
		merge = selectedPull(t)
		if takesMergeAtMove(st.s, t) {
			st.takeMerge(t, step, StepRecord{Task: t.ID, Place: t.At, Role: step.Role, Claim: claim}, merge.Key, ended)
			return
		}
		if merge.State == PullRequestMerged && merge.MergedIntoIssueBase {
			st.tellEnded(ended)
			return
		}
	}
	entry := max(highestEntry(st.s.Runs, step.Role), roleEntry(st.s.Entries, step.Role)) + 1
	st.s.Runs = putRun(st.s.Runs, Run{Task: t.ID, Place: t.At, Role: step.Role, Claim: claim, Entry: entry, MovedBack: movedBack, Given: true})
	if step.Role == Reviewer {
		st.s.Linked = withoutLinkedDecisions(st.s.Linked)
	}
	st.owe(Effect{Kind: EffectOweTask, Owe: Owe{Claim: claim, Role: step.Role, Task: t.ID, Place: t.At, Phase: step.Phase, Entry: entry,
		MovedBack: movedBack, Report: carried, Reason: reason, Failed: failed, FromAgentWait: fromAgent, Fresh: fresh}})
	st.rememberRunningAgent(t, step, claim)
	st.tellEnded(ended)
	// A take CloseHeld holds tells the owner what holds it, and the task keeps the merge as its
	// witness without taking it, so no move back returns it while the hold stands (R7, R12).
	if step.Phase == Merging && merge.mergedToMain() {
		st.emit(Effect{Kind: EffectTellCloseHolds, Merge: merge.Key})
		if ti, found := taskIndex(st.s.Tasks, t.ID); found {
			st.keepWitness(ti, merge.Key)
		}
	}
}

// EffectTellCloseHolds has the runner tell the owner what holds the close of a merge already made
// as the issue's own, where a link or the boot holds its issue-final take (CloseHeld,
// takesMergeAtMove): at the move into merging that owes the merger for it, or at the merge place
// where its task stands (standAtMerge). The runner tells each link of the issue's set that holds
// the close and no notice named yet (the engine's tellHolds), or nothing while this process's boot
// has not taken the links.
const EffectTellCloseHolds EffectKind = "tell_close_holds"

// EffectAwaitAgent names the start a step's busy agent holds in place of owing it: Owe as owe_task's,
// Entry 0, since no entry is raised (the engine's waitForAgent and KeepWaitedStart).
const EffectAwaitAgent EffectKind = "await_agent"

// agentBusyUnder says whether the step of t at its place waits for the agent identity rather than
// starts (the engine's waitForAgent): a claim of it works the step of another task, running there
// with no wait (agentHeld), or another task already waits for it. A merge reserves its merger's
// agent, so a second merge waits for the first to release it (D4); a merge whose selected pull
// request GitHub already merged, to main or into another issue's branch, starts no merger
// (startsNoMerger) and so neither waits nor reserves. A task with no plan rows and a step its owner
// works reserve no agent (stepAgentsAt). It reads the one step at the task's place: no plan the
// daemon registers runs two steps together (plan.Refusals refuses every join), and the pull request
// that turns joins back on gives this read the join's steps first.
func agentBusyUnder(s State, t Task, step LineStep, claim string, identity agentIdentity) bool {
	if t.ID == "" || claim == "" || step.Owner || step.Phase == Merging && startsNoMerger(s, t) {
		return false
	}
	if agentHeld(s, t.ID, step, identity) {
		return true
	}
	if s.RunningAgentsKnown {
		for _, w := range s.AgentWaiters {
			if (w.Task != t.ID || w.Start.AuxiliaryRead != nil) && w.Generation == s.Generation && !w.ChildrenHeld &&
				invalidAgentWait(s, w) == "" && agentsMatch(identity, agentIdentity{planned: w.Agent, claim: w.ClaimAgent}) {
				return true
			}
		}
		return false
	}
	for _, u := range s.Tasks {
		other, ok := stepAt(u, u.At)
		if u.ID != t.ID && ok && u.State == TaskRunning && u.Wait == WaitAgent && !u.AgentHeldByChildren &&
			agentsMatch(identity, agentOfStep(other, claimOf(s, u, u.At))) {
			return true
		}
	}
	return false
}

// agentHeld says whether a task other than except holds identity, the agent of step: for a merge,
// another task's merge whose merger works it (mergerHeld); for any other step, the running agents
// (agentRunning).
func agentHeld(s State, except string, step LineStep, identity agentIdentity) bool {
	if auxiliaryAgentHeld(s, identity) {
		return true
	}
	if step.Phase == Merging {
		return mergerHeld(s, except, identity)
	}
	return agentRunning(s, except, identity)
}

// mergerHeld says whether a task other than except stands at its merge with its merger at work, on
// identity's agent: running or held there, waiting for nothing, and a merge that starts a merger
// (startsNoMerger, on the pull request its merge run selected). The task's move out of its merge,
// its take included, releases the agent.
func mergerHeld(s State, except string, identity agentIdentity) bool {
	for _, u := range s.Tasks {
		step, ok := stepAt(u, u.At)
		if u.ID == except || !ok || step.Phase != Merging || u.State != TaskRunning && u.State != TaskHeld || u.Wait != "" ||
			startsNoMerger(s, u) {
			continue
		}
		if agentsMatch(identity, agentOfStep(step, claimOf(s, u, u.At))) {
			return true
		}
	}
	return false
}

// startsNoMerger says whether t's merge starts no merger, on the pull request t's run selected
// (selectedPull), the one enterReady decides on, never its branch-ranked row where the two differ:
// GitHub already merged it to main, which t's move into the merge takes (takesMergeAtMove), or
// into another issue's branch, where t stands with no worker (enterReady). A merge to main whose
// issue-final take a link or the boot holds starts the merger, which waits for its agent as any
// merger does.
func startsNoMerger(s State, t Task) bool {
	merge := selectedPull(t)
	return takesMergeAtMove(s, t) || merge.State == PullRequestMerged && merge.MergedIntoIssueBase
}

// agentBusy is the busy read of a move's own entry, under the agents the line gives the step: enter
// forgets the task's running agent before it asks, so no stored claim of its own stands to read.
func agentBusy(s State, t Task, step LineStep, claim string) bool {
	return agentBusyUnder(s, t, step, claim, agentOfStep(step, claim))
}

// startBusy is the busy read of a start the engine hands the core, under the agent that start runs as
// (startIdentity).
func startBusy(s State, t Task, step LineStep, claim string) bool {
	return agentBusyUnder(s, t, step, claim, startIdentity(s, t, step, claim))
}

// takesMergeAtMove says whether t's merge takes a merge already made, a take the core alone decides
// and the engine carries (Engine.TakeMerge): the pull request t's run selected (selectedPull: its
// departing run's at the move into merging, its merge run's where it stands at its merge, else its
// branch-ranked row) is named and merged to main, so the merge taken is t's own, never that of the
// pull request the loader gives the state for the event's task. A link or the boot that holds the
// issue's close (CloseHeld) holds only the take that would enter verifying (lastToFinish), where the
// core owes the merger and the issue waits in merging; an earlier take ends only its task. It reads
// neither onMain nor TakenMerge. A merge into
// another issue's branch starts no merger and takes nothing (startsNoMerger): the task stands at its
// merge, as enter leaves it.
func takesMergeAtMove(s State, t Task) bool {
	return selectedPull(t).mergedToMain() && (!s.CloseHeld || !lastToFinish(s.Tasks, t.ID))
}

// takeMerge takes, as t's own, the merge GitHub already made of merge, the pull request t's run
// selected, at the merge step t moves into or stands at, or at the hand-off of the start of the
// merger of t already at its merge (awaitAgent), rec naming that step: no merger is owed, the
// merger's completion is owed for t's merge alone and only where a run of the merger given its task
// stands there (the engine's mergedEntry), t keeps merge as taken (TakenMerge) unless it holds a
// witness already (an early merge of its own pull request to main or a hold that ended on main
// left one, keepWitness; the record keeps one per task, the carrier's record.KeepTakenMerge), and the
// runner takes the merge after the owner is told of the step
// the move ended. t's running agent is forgotten: no merger starts, and the record reads the
// occupant of a task at its merge from no step. t stands done at its merge, and the issue goes on
// with its other tasks; the take that leaves no other task unfinished (lastToFinish) stands t in
// verifying, the issue's final phase.
func (st *stepping) takeMerge(t Task, step LineStep, rec StepRecord, merge PullRequestKey, ended Notice) {
	st.forgetRunningAgent(t.ID)
	st.s.MergerOwed = slices.DeleteFunc(slices.Clone(st.s.MergerOwed), func(d MergerDebt) bool { return d.Task == t.ID })
	if len(st.s.MergerOwed) == 0 {
		st.s.MergerOwed = nil
	}
	if entry, ran := entryRun(st.s.Runs, t.ID, t.At, step.Role); ran && entry.Given {
		st.oweMerger(t.ID, entry.Entry)
	}
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	t.State = TaskDone
	if !takenOwnMerge(t) {
		t.TakenMerge = merge
	}
	if lastToFinish(st.s.Tasks, t.ID) {
		t.State = TaskVerifying
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.tellEnded(ended)
	st.emit(Effect{Kind: EffectTakeMerge, Step: rec, Merge: merge})
}

// lastToFinish says whether every task of tasks but task is done (inputDone: done, verifying, or
// passed with its work on main, standsOnMain), so the take of task's merge is the issue's last and
// the issue enters verifying (D2), which the engine's take writes as the core chose it, reading no
// plan (writeTake). A task that merges by itself stands at its merge until its own take, and it, any
// task still working, waiting or held, and a task that passed its steps but still waits for its
// attestation or ancestry check (finishAttested), keep the issue running: closing over that task
// would skip its attestation (R24). A passed task whose work is on main holds nothing, since no
// return can reach it and main's checks raise its defect (standsOnMain). When a task that held the
// issue later becomes done, the settle moves the issue (finishAttested, issueFinalDecision).
func lastToFinish(tasks []Task, task string) bool {
	return !slices.ContainsFunc(tasks, func(u Task) bool { return u.ID != task && !inputDone(u) })
}

// tellEnded tells the owner of the step a move ended, where the move ended one: a task an
// attester's failure returns ends no step of its own.
func (st *stepping) tellEnded(ended Notice) {
	if ended.Kind != "" {
		st.emit(Effect{Kind: EffectNotice, Notice: ended})
	}
}

// owe owes e's task (e.Owe), opens its obligation, whose episode is the owe effect's id, and keeps it
// in Owed until its delivery, its step's report or its withdrawal settles it.
func (st *stepping) owe(e Effect) {
	o := e.Owe
	id := st.emit(e)
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: ObligationStep, Subject: subjectOf(st.s.Issue, o.Task, o.Place, o.Role, o.Entry),
		Episode: int64(id), Owner: st.s.Owner, WorkLimit: core.DeliverBound}})
	st.s.Owed = append(slices.Clone(st.s.Owed), Owed{Effect: id, Claim: o.Claim, Task: o.Task, Place: o.Place, Role: o.Role,
		Entry: o.Entry, Auxiliary: o.AuxiliaryRead != nil})
}

// closeOwed closes, with outcome, the obligation of each owed task match takes, in Owed's order, and
// drops those tasks.
func (st *stepping) closeOwed(match func(Owed) bool, outcome core.Outcome) {
	var kept []Owed
	for _, o := range st.s.Owed {
		if !match(o) {
			kept = append(kept, o)
			continue
		}
		st.emit(Effect{Kind: EffectClose, Close: core.Close{Kind: ObligationStep, Subject: subjectOf(st.s.Issue, o.Task, o.Place, o.Role, o.Entry),
			Episode: int64(o.Effect), Outcome: outcome}})
	}
	if len(kept) != len(st.s.Owed) {
		st.s.Owed = kept
	}
}

// mootOwed withdraws, by the cause by names, the obligation of each owed task match takes, in Owed's
// order, and drops those tasks.
func (st *stepping) mootOwed(match func(Owed) bool, by core.Withdrawal) {
	var kept []Owed
	for _, o := range st.s.Owed {
		if !match(o) {
			kept = append(kept, o)
			continue
		}
		st.emit(Effect{Kind: EffectMoot, Moot: core.Moot{Kind: ObligationStep, Subject: subjectOf(st.s.Issue, o.Task, o.Place, o.Role, o.Entry),
			Episode: int64(o.Effect), By: by}})
	}
	if len(kept) != len(st.s.Owed) {
		st.s.Owed = kept
	}
}

// subjectOf is the subject of the obligation of a task owed for the run of role at place of task, at
// entry: one run's task, which the issue's key makes the project's.
func subjectOf(issue, task string, place int64, role string, entry int64) string {
	return fmt.Sprintf("%s/%s/%d/%s/%d", issue, task, place, role, entry)
}

// handoffOf is the word of the handoff record a phase ends with and the role that writes it, as
// internal/phase's Handoff holds them; "" for a phase that ends with none.
func handoffOf(p Phase) (word, writer string) {
	switch p {
	case Planning:
		return "plan", Planner
	case Implementing:
		return "implement", Implementer
	case Testing:
		return "test", Tester
	case Reviewing:
		return "review", Reviewer
	}
	return "", ""
}

func stepAt(t Task, place int64) (LineStep, bool) {
	if place < 1 || place > int64(len(t.Line)) {
		return LineStep{}, false
	}
	return t.Line[place-1], true
}

func implementationCompletion(t Task, stands Phase, verdict string) bool {
	if stands == Implementing {
		return true
	}
	if stands != StepPhase || verdict != VerdictPass {
		return false
	}
	step, _ := stepAt(t, t.At)
	return step.Implements
}

// stepRow is the row of the step t stands at: its role's row at t's place, or the zero row rowAt
// answers where none is kept. The settle of the attestations reads the same row inline
// (attest.go:1033), and a pull request event reads it through stepRow.
func stepRow(s State, t Task) Row {
	step, _ := stepAt(t, t.At)
	return rowAt(s.Rows, t.ID, t.At, step.Role)
}

func isStepPlace(t Task, place int64) bool {
	step, ok := stepAt(t, place)
	return ok && step.Phase != Retro && step.Phase != Merging
}

func standing(t Task) Phase {
	switch t.State {
	case TaskRunning, TaskPassed:
		if step, ok := stepAt(t, t.At); ok {
			return step.Phase
		}
		return Admitted
	case TaskHeldForChildren, TaskHeld:
		return Held
	case TaskAwaitingChildren:
		return AwaitingChildren
	case TaskVerifying:
		return Verifying
	}
	return Done
}

func stoodAt(t Task) Phase {
	if step, ok := stepAt(t, t.At); ok && t.State == TaskHeldForChildren {
		return step.Phase
	}
	return standing(t)
}

// runsStep says t, running at step at place, runs that step: it does not wait for its agent (a
// held start, which raises no run while the agent is busy), and no start of it there is owed above
// the run the record holds there (supersedingEntry: a refused start, whose run the record does not
// hold). So a task whose owed start has no run has no current run there (rule 9a, which passes the
// place ActivePlace admitted) and makes no role run its phase (runsAt, rule 8, which passes the
// task's own place), and a task that runs no run and is owed nothing (a carried task) still runs
// its step.
func runsStep(s State, t Task, place int64, step LineStep) bool {
	run, _ := entryRun(s.Runs, t.ID, place, step.Role)
	return t.Wait != WaitAgent && supersedingEntry(s.Owed, t.ID, place, step.Role, run.Entry) == run.Entry
}

// runsAt says some running task stands at p with role on its place and runs that step (runsStep).
func runsAt(s State, p Phase, role string) bool {
	for _, t := range s.Tasks {
		if step, ok := stepAt(t, t.At); ok && t.State == TaskRunning && step.Phase == p && step.Role == role && runsStep(s, t, t.At, step) {
			return true
		}
	}
	return false
}

// workingRoles is the role of each running task's step standing at p, a parent's retro step held for
// its children among them.
func workingRoles(tasks []Task, p Phase) []string {
	var roles []string
	for _, u := range tasks {
		if step, ok := stepAt(u, u.At); ok && (u.State == TaskRunning || u.State == TaskHeldForChildren) && step.Phase == p {
			roles = append(roles, step.Role)
		}
	}
	return roles
}

func rolePlace(t Task, role string) int64 {
	if step, ok := stepAt(t, t.At); ok && step.Role == role {
		return t.At
	}
	for p := int64(1); p <= int64(len(t.Line)); p++ {
		if t.Line[p-1].Role == role {
			return p
		}
	}
	return 0
}

func stepCount(t Task) int64 {
	var n int64
	for p := int64(1); p <= int64(len(t.Line)); p++ {
		if isStepPlace(t, p) {
			n++
		}
	}
	return n
}

func returnTarget(t Task) int64 {
	if t.At < 2 {
		return 0
	}
	step, _ := stepAt(t, t.At)
	return int64(ImplementationBefore(int(min(t.At-1, int64(len(t.Line)))), step.Attests, func(place int) bool {
		return t.Line[place-1].Implements && isStepPlace(t, int64(place))
	}))
}

// ImplementationBefore chooses from the n preceding steps. An attesting failure returns to the
// last implementation; any other failure returns to the first. Zero means none.
func ImplementationBefore(n int, attests bool, implements func(place int) bool) int {
	place, advance := 1, 1
	if attests {
		place, advance = n, -1
	}
	for place >= 1 && place <= n {
		if implements(place) {
			return place
		}
		place += advance
	}
	return 0
}

// returnRefusal is why a fail that names step n to return to from site is refused, "" where it may.
// The one task of an issue with no plan rows (ID "") has no step to name. Each step is named by its
// plan's word (stepWord) in "step N (word)", and in the list of the task's steps as its plan writes
// it, with its key (stepListWord, plan.Words).
func returnRefusal(issue string, t Task, site int64, reported Phase, n int64) string {
	if t.ID == "" {
		return returnNoPlanWords(n, issue)
	}
	if site == 0 {
		var words []string
		for p := int64(1); p <= int64(len(t.Line)); p++ {
			if isStepPlace(t, p) {
				words = append(words, stepListWord(t.Line[p-1]))
			}
		}
		return returnNoStepWords(n, t.ID, issue, reported, strings.Join(words, " "))
	}
	sent := fmt.Sprintf("step %d (%s)", site, stepWord(t.Line[site-1]))
	switch t.Line[site-1].Phase {
	case Retro:
		sent = "retro"
	case Merging:
		sent = "merge"
	}
	steps := stepCount(t)
	switch {
	case n > steps:
		return returnPastWords(n, t.ID, issue, steps, sent)
	case n >= site:
		return returnNotBeforeWords(n, stepWord(t.Line[n-1]), t.ID, issue, sent)
	}
	return ""
}

func ranUnreported(row Row, entry Run, claim string) bool {
	return claim != "" && row.Completed == 0 && entry.Given && !entry.BeforeWait
}

func leftItsPhase(s State, t Task, row Row, entry Run, r Report) bool {
	at := stoodAt(t)
	if r.Role == Merger && (at == Verifying || at == Done) && owesMerger(s, t.ID) {
		return ranUnreported(row, entry, r.Claim)
	}
	if at == Admitted {
		return false
	}
	works := workingRoles(s.Tasks, at)
	if len(works) == 0 || slices.Contains(works, r.Role) {
		return false
	}
	return ranUnreported(row, entry, r.Claim)
}

// reportedPhase is the phase of r's own run (reportedRun): the phase its start recorded, which a
// later version of the plan does not change, else the phase of its place on its task's line;
// stands where neither is.
func reportedPhase(s State, r Report, stands Phase) Phase {
	found, ok := reportedRun(s, r)
	if !ok {
		return stands
	}
	if found.Phase != "" {
		return found.Phase
	}
	if ti, ok := taskIndex(s.Tasks, found.Task); ok {
		if step, ok := stepAt(s.Tasks[ti], found.Place); ok {
			return step.Phase
		}
	}
	return stands
}

// reportedRun is r's own run: the run of its claim and role at its entry, else its claim's run of
// the highest entry; none for a report that names no claim.
func reportedRun(s State, r Report) (Run, bool) {
	if r.Claim == "" {
		return Run{}, false
	}
	if found := exactReportRun(s.Runs, r); found != nil && found.AuxiliaryRead == nil {
		return *found, true
	}
	var found *Run
	for i := range s.Runs {
		run := &s.Runs[i]
		if run.AuxiliaryRead == nil && run.Claim == r.Claim && (found == nil || run.Entry > found.Entry) {
			found = run
		}
	}
	if found == nil {
		return Run{}, false
	}
	return *found, true
}

func exactReportRun(runs []Run, r Report) *Run {
	if r.Entry <= 0 || r.Claim == "" {
		return nil
	}
	for i := range runs {
		run := &runs[i]
		if run.Claim == r.Claim && run.Role == r.Role && run.Entry == r.Entry {
			return run
		}
	}
	return nil
}

// ActivePlace says the place of task's line is one of t's active places, where t's current runs
// stand (rule 9a): today t's own place on t's own line, the one place a task stands at, and never a
// place off its line (0). It is rule 9a's one reading of where t stands: ReportPlaced reads every
// place through it, t's own place, the report's role's and the report's run's, and runsStep reads
// the place it admitted, so a task that stands at several places at once widens this function
// alone. A wait for the agent is the task's own (Task.Wait), not its step's.
func ActivePlace(t Task, task string, place int64) bool {
	return task == t.ID && place >= 1 && place == t.At
}

// ReportPlace is what rule 9a reads of a report of the phase its task stands at, the one input the
// core's report and the owed route each build: Task, the task; Place, the place the task's line
// gives the report's role; RunsStep, that the task runs its step there (runsStep: a task that waits
// for its agent has no current run, whatever another task runs); Own, that the report's own run of
// its role is found; RunTask and RunPlace, that run's task and place.
type ReportPlace struct {
	Task     Task
	Place    int64
	RunsStep bool
	Own      bool
	RunTask  string
	RunPlace int64
}

// ReportPlaced is rule 9a's condition, the one test the core's report and the owed route read:
// p.Place is an active place of the task, the task runs its step there, and the report's own run,
// where one is found, is at an active place of the task. A task whose own place is no active place
// (it stands at no place of its line: an issue with no plan rows at admitted, a place a later plan
// version took off the line) is outside rule 9a, and the rules after it answer its report as before.
func ReportPlaced(p ReportPlace) bool {
	t := p.Task
	return !ActivePlace(t, t.ID, t.At) ||
		ActivePlace(t, t.ID, p.Place) && p.RunsStep && (!p.Own || ActivePlace(t, p.RunTask, p.RunPlace))
}

// Superseded says a start the core owes at a run's place and role, of entry superseding, supersedes
// the run of entry it is read against (rule 7a): the owed start's entry is above the run's.
func Superseded(superseding, entry int64) bool {
	return superseding > entry
}

// StepStands is the one test of whether a claim's completion of its step is read as its task's
// current run, which the owed route reads to tell the claim it owes its step: no start the core owes
// supersedes the run it is read against (Superseded, rule 7a, superseding and entry as there), and
// the report is placed (ReportPlaced, rule 9a). The core's report refuses each failure with its own
// code, HANDOFF_RUN_SUPERSEDED or HANDOFF_NOT_CURRENT_STEP.
func StepStands(p ReportPlace, superseding, entry int64) bool {
	return !Superseded(superseding, entry) && ReportPlaced(p)
}

// reportPlaced is ReportPlaced over s, with place rolePlace(t, r.Role) and r's own run reportedRun's
// (an entry-0 run of r's claim included, which the loader reads only as r's own run or as the later
// run at its task's place).
func reportPlaced(s State, t Task, place int64, r Report) bool {
	step, ok := stepAt(t, place)
	run, found := reportedRun(s, r)
	return ReportPlaced(ReportPlace{Task: t, Place: place, RunsStep: !ok || runsStep(s, t, place, step),
		Own: found && run.Role == r.Role, RunTask: run.Task, RunPlace: run.Place})
}

// ownRunOn is the run of a report whose role works no step of task: r's own run (reportedRun) where
// it is a run of task and of r's role, else none. The role's newer run of another task is never
// read: a late report of a task a plan version left without its role's step would else take that
// other task's row and step record.
func ownRunOn(s State, r Report, task string) (Run, bool) {
	if run, ok := reportedRun(s, r); ok && run.Task == task && run.Role == r.Role {
		return run, true
	}
	return Run{}, false
}

// ReportSite is where a report is read on a state (ReportSiteOf): the index of the task it is read
// on, its role's place there, the row it completes where the step takes it, and the run of its role
// that row stands on, with whether the record holds one.
type ReportSite struct {
	Task  int
	Place int64
	Row   Row
	Entry Run
	Ran   bool
}

// ReportSiteOf reads the task and place of a report and the latest row and run there.
// For a role its task gives no place, it reads r's own run of that task (ownRunOn) and the row of
// that run's place, else the row at place 0.
func ReportSiteOf(s State, r Report) (ReportSite, bool) {
	if run, ok := exactAuxiliaryRun(s, r); ok {
		if i, found := taskIndex(s.Tasks, r.Task); found && run.Task == r.Task {
			return ReportSite{Task: i, Place: run.Place, Row: Row{Task: run.Task, Place: run.Place, Role: run.Role},
				Entry: run, Ran: true}, true
		}
		return ReportSite{}, false
	}
	ti, found := taskIndex(s.Tasks, scopeTask(s, r))
	if !found {
		return ReportSite{}, false
	}
	t := s.Tasks[ti]
	place := rolePlace(t, r.Role)
	var entry Run
	var ran bool
	rowPlace := place
	if place == 0 {
		if entry, ran = ownRunOn(s, r, t.ID); ran {
			rowPlace = entry.Place
		}
	} else {
		entry, ran = entryRun(s.Runs, t.ID, place, r.Role)
		if entry.Entry != r.Entry || entry.Claim != r.Claim {
			if exact := exactReportPlace(s.Runs, t, r); exact != 0 && exact != place {
				place, rowPlace = exact, exact
				entry, ran = entryRun(s.Runs, t.ID, place, r.Role)
			}
		}
	}
	return ReportSite{Task: ti, Place: place, Row: rowAt(s.Rows, t.ID, rowPlace, r.Role), Entry: entry, Ran: ran}, true
}

func exactReportPlace(runs []Run, t Task, r Report) int64 {
	run := exactReportRun(runs, r)
	if run == nil || run.AuxiliaryRead != nil || run.Task != t.ID {
		return 0
	}
	step, found := stepAt(t, run.Place)
	if !found || step.Role != run.Role {
		return 0
	}
	return run.Place
}

func entryRun(runs []Run, task string, place int64, role string) (Run, bool) {
	var found Run
	ran := false
	for _, run := range runs {
		if run.AuxiliaryRead == nil && run.Task == task && run.Place == place && run.Role == role && (!ran || run.Entry > found.Entry) {
			found, ran = run, true
		}
	}
	return found, ran
}

// roleEntryRun is role's run of its highest entry on the issue, the entry of a role its task gives
// no place: equal entries prefer the later task, then the later place (record.RoleEntryRun). Rules
// 7 to 8 judge a report at place 0 against it; the run and row the report completes are its own
// (ownRunOn).
func roleEntryRun(runs []Run, role string) (Run, bool) {
	var found Run
	ran := false
	for _, run := range runs {
		if run.AuxiliaryRead == nil && run.Role == role && (!ran || cmp.Or(cmp.Compare(run.Entry, found.Entry), cmp.Compare(run.Task, found.Task), cmp.Compare(run.Place, found.Place)) > 0) {
			found, ran = run, true
		}
	}
	return found, ran
}

func highestEntry(runs []Run, role string) int64 {
	var high int64
	for _, run := range runs {
		if run.Role == role && run.Entry > high {
			high = run.Entry
		}
	}
	return high
}

// roleEntry is the highest entry the record holds for role (Entries), 0 for none.
func roleEntry(entries []RoleEntry, role string) int64 {
	if i, found := slices.BinarySearchFunc(entries, role, func(e RoleEntry, role string) int { return cmp.Compare(e.Role, role) }); found {
		return entries[i].Entry
	}
	return 0
}

func owes(owed []Owed, claim string, run Run) bool {
	for _, o := range owed {
		if o.Claim == claim && o.Task == run.Task && o.Place == run.Place && o.Entry == run.Entry {
			return true
		}
	}
	return false
}

// supersedingEntry is the highest entry above entry that owed holds for task at place and role,
// else entry. A start the core owes there above the run the record holds is one whose run the
// record does not hold (the core puts the run of each entry it owes beside the owe, enterReady, and
// the engine opens it with the owe): its start was refused, its role or model gone, and that start
// supersedes the run of entry.
func supersedingEntry(owed []Owed, task string, place int64, role string, entry int64) int64 {
	high := entry
	for _, o := range owed {
		if o.Task == task && o.Place == place && o.Role == role && o.Entry > high {
			high = o.Entry
		}
	}
	return high
}

// scopeTask is the task r is read on (the engine's completionScope): an issue with no plan rows is
// its one task; else the task r names; for one that names none, the task of its claim's run of the
// highest entry; with no claim, the first running task whose step is its role's; with a claim, the
// first held task (held for its children too) whose step is its role's, else, for the role's own
// claim, the task that merges.
// "" where none is, which no task of a plan holds.
func scopeTask(s State, r Report) string {
	if len(s.Tasks) == 1 && s.Tasks[0].ID == "" {
		return ""
	}
	if r.Task != "" {
		return r.Task
	}
	if r.Claim == "" {
		for _, t := range s.Tasks {
			if step, ok := stepAt(t, t.At); ok && t.State == TaskRunning && step.Role == r.Role {
				return t.ID
			}
		}
		return ""
	}
	var latest *Run
	for i, run := range s.Runs {
		if run.Claim == r.Claim && (latest == nil || run.Entry > latest.Entry) {
			latest = &s.Runs[i]
		}
	}
	if latest != nil {
		return latest.Task
	}
	for _, t := range s.Tasks {
		if step, ok := stepAt(t, t.At); ok && (t.State == TaskHeld || t.State == TaskHeldForChildren) && step.Role == r.Role {
			return t.ID
		}
	}
	if r.OwnClaim {
		for _, t := range s.Tasks {
			if slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Phase == Merging }) {
				return t.ID
			}
		}
	}
	return ""
}

// runsFreeAt reports whether the task id runs at place and waits for nothing: the one case where a
// report behind its role's entry sends that entry again (rule 8c). A task in any wait gets the
// refusal alone, and the release of its wait owes a fresh entry.
func runsFreeAt(tasks []Task, id string, place int64) bool {
	i, ok := taskIndex(tasks, id)
	return ok && tasks[i].State == TaskRunning && tasks[i].Wait == "" && tasks[i].At == place
}

func taskIndex(tasks []Task, id string) (int, bool) {
	for i, t := range tasks {
		if t.ID == id {
			return i, true
		}
	}
	return 0, false
}

func rowOf(rows []Row, task string, place int64, role string) (Row, bool) {
	for _, row := range rows {
		if row.Task == task && row.Place == place && row.Role == role {
			return row, true
		}
	}
	return Row{}, false
}

func rowAt(rows []Row, task string, place int64, role string) Row {
	if row, ok := rowOf(rows, task, place, role); ok {
		return row
	}
	return Row{Task: task, Place: place, Role: role}
}

func putTask(tasks []Task, i int, t Task) []Task {
	tasks = slices.Clone(tasks)
	tasks[i] = t
	return tasks
}

func putApplied(applied []Applied, a Applied) []Applied {
	return put(applied, a, func(x, y Applied) int { return cmp.Compare(x.Key, y.Key) })
}

func putRow(rows []Row, row Row) []Row {
	return put(rows, row, func(x, y Row) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role))
	})
}

func putRun(runs []Run, run Run) []Run {
	return put(runs, run, func(x, y Run) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role), cmp.Compare(x.Entry, y.Entry))
	})
}

// put is list with v in the place its key sorts to, replacing the element of the same key, in a new
// slice: the list the step was given stays as it was.
func put[T any](list []T, v T, compare func(T, T) int) []T {
	i, found := slices.BinarySearchFunc(list, v, compare)
	out := slices.Clone(list)
	if found {
		out[i] = v
		return out
	}
	return slices.Insert(out, i, v)
}
