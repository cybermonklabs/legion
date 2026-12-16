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
		return pullRequestEvent(s, e.At, e.PullRequest)
	case EventAgentAvailable:
		return agentAvailable(s, e.At, e.AgentGeneration, nil)
	case EventAgentWaitsWithdrawn:
		return agentWaitsWithdrawn(s, e.At, e.AgentGeneration, e.AgentWithdrawal)
	case EventAwaitAgent:
		return awaitAgent(s, e.At, e.AgentStart)
	case EventSettle:
		return settle(s, e.At)
	case EventSettleStart:
		return settleStart(s, e.At, e.Starting)
	case EventWorkPoint:
		if e.Point.Kind == "start" {
			return agentAvailable(s, e.At, s.Generation, &e.Point)
		}
	case EventHeadFailed:
		return headFailed(s, e.At, e.HeadFailed)
	}
	return s, nil
}

// Recorded says whether r is a report already applied with the same body, or a merger's repeat its
// receipt says was taken (rule 3), which Step answers with no effect and the runner answers
// HANDOFF_ALREADY_RECORDED.
func Recorded(s State, r Report) bool {
	a, ok := appliedOf(s.Applied, r.Key)
	return ok && a.Report == r.Body || !ok && r.Write != WriteKeyReused && r.Write != WriteFailed && recoversByReceipt(s, r)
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
	if a, ok := appliedOf(s.Applied, r.Key); ok {
		if a.Report == r.Body {
			return s, nil
		}
		return st.refuse(409, "HANDOFF_RETRY_CHANGED", retryChangedWords(s.Issue))
	}
	switch r.Write {
	case WriteKeyReused:
		return st.refuse(409, "HANDOFF_RETRY_CHANGED", retryChangedWords(s.Issue))
	case WriteFailed:
		return st.refuse(502, "DISPATCH_WRITE_FAILED", writeFailedWords(s.Issue))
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
	ti, found := taskIndex(s.Tasks, scopeTask(s, r))
	if !found {
		return st.refuseSpent(r, "HANDOFF_NOT_CURRENT_PHASE", noStepOfPlanWords(r.Role, s.Issue))
	}
	t := s.Tasks[ti]
	if t.State == TaskPassed {
		return st.refuseSpent(r, "HANDOFF_NOT_CURRENT_PHASE", passedWords(t.ID, s.Issue))
	}
	stands := standing(t)
	place := rolePlace(t, r.Role)
	row := rowAt(s.Rows, t.ID, place, r.Role)
	entry, ran := entryRun(s.Runs, t.ID, place, r.Role)
	if place == 0 {
		if entry, ran = roleEntryRun(s.Runs, r.Role); ran {
			row = rowAt(s.Rows, entry.Task, entry.Place, r.Role)
		}
	}
	worker := entry.Claim
	if _, ok := stepAt(t, place); ok && !ran {
		worker = claimOf(s, t, place)
	}
	if t.ID != "" && worker != "" && r.Claim != "" && r.Claim != worker {
		return st.refuse(409, "HANDOFF_NOT_THE_STEPS_WORKER", notTheStepsWorkerWords(r.Claim, r.Role, s.Issue, worker))
	}
	if r.Entry != 0 && entry.Entry != 0 && r.Entry != entry.Entry {
		switch {
		case !runsAt(s.Tasks, stands, r.Role):
			return st.refuse(409, "HANDOFF_NOT_CURRENT_PHASE", notCurrentPhaseWords(r.Role, stands, s.Issue))
		case r.Entry > entry.Entry:
			return st.refuse(409, "HANDOFF_STALE_ENTRY", unraisedEntryWords(s.Issue, r.Role, stands, entry.Entry, r.Entry))
		}
		word, _ := handoffOf(stands)
		if clause := behindClause(word != "", r.Commit, s.PullRequest.Head, entry.MovedBack); clause != "" {
			step, _ := stepAt(t, entry.Place)
			owe := Owe{Claim: r.Claim, Role: entry.Role, Task: entry.Task, Place: entry.Place, Phase: step.Phase, Entry: entry.Entry, MovedBack: entry.MovedBack}
			if owes(s.Owed, r.Claim, entry) {
				owe.Resent = true
				st.emit(Effect{Kind: EffectOweEntry, Owe: owe})
			} else {
				st.owe(EffectOweEntry, owe)
			}
			return st.refuse(409, "HANDOFF_STALE_ENTRY", staleEntryWords(s.Issue, r.Role, stands, entry.Entry, r.Entry, clause))
		}
	}
	reported := reportedPhase(s, r, stands)
	current := reported == stands && (stands != StepPhase || runsAt(s.Tasks, StepPhase, r.Role))
	if !current && !leftItsPhase(s, t, row, entry, r) {
		return st.refuseSpent(r, "HANDOFF_NOT_CURRENT_PHASE", notCurrentPhaseWords(r.Role, stands, s.Issue))
	}
	if s.Lingers {
		return st.refuseSpent(r, "TREE_LINGERING", lingeringWords(s.Tree, r.Role, reported, s.Issue))
	}
	if r.ReturnTo > 0 {
		site := stepOfRole(t, r.Role)
		if current {
			site = t.At
		}
		if words := returnRefusal(s.Issue, t, site, reported, r.ReturnTo); words != "" {
			return st.refuseSpent(r, "RETURN_REFUSED", words)
		}
	}
	if words, fenced := mergedForwardRefusal(s, t, r, reported, current); fenced {
		return st.refuseSpent(r, "HANDOFF_HEAD_MERGED_FORWARD", words)
	}
	lateReview := current && lateReviewReport(s, t, row, entry, r)
	kept, code, words := attestationOf(s, t, row, entry, r, current, lateReview)
	if code != "" {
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
	if endsRetro && r.Rating == 0 && r.MustRate {
		return st.refuse(400, "PLAN_RATING_REQUIRED", ratingRequiredWords(completionOfWords(reported, s.Issue)))
	}
	if !endsRetro && r.Rating != 0 {
		return st.refuse(400, "PLAN_RATING_UNEXPECTED", ratingUnexpectedWords(completionOfWords(reported, s.Issue)))
	}

	before := reviewRound(s, t, row, at)
	row.Reviews = reviewHistory(s, t, row, r.Role)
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
		if r.Role == Merger && stands == Verifying && s.MergerOwed {
			st.s.MergerOwed = false
			st.mergerCompleted(r, entry)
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
		Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}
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
	switch stands {
	case Planning, Retro:
		st.moveOn(ti, carried, ended, worked)
	case Implementing:
		switch {
		case r.GitHubUnread && pr.State == PullRequestOpen && pr.Head != r.Commit:
			st.tellPullRequestAtAnotherHead(t, r.Commit, pr)
		case letsImplementationMove(pr):
			st.moveOn(ti, carried, ended, worked)
		}
	case Testing, StepPhase:
		if stands == StepPhase {
			st.s.Rows = putRow(st.s.Rows, reviewedHead(s, row, entry, r))
		}
		switch r.Verdict {
		case VerdictPass:
			st.moveOn(ti, carried, ended, worked)
		case VerdictFail:
			st.returnWork(ti, r.ReturnTo, carried, "", stands == StepPhase && reviewFails(t), ended, worked)
		}
	case Reviewing:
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
// worked says: passed, unless the caller named another Result (failed, for a failure no return can
// take back, defectOf). On an attesting plan a pass the merge's gate holds moves and tells nothing,
// and ends its run where the task was not already waiting for attestation (passAttested, the
// engine's waitAttestation). The task's count of runs again is 0 after it, whether the task moves
// to its next place, is done, or waits for attestation (design row 4 of INFRA-3570).
func (st *stepping) moveOn(ti int, carried Handoff, ended Notice, worked StepRecord) {
	if worked.Result == "" {
		worked.Result = ResultPassed
	}
	waited := st.s.Tasks[ti].Wait == WaitAttestation
	held := st.passAttested(ti)
	st.resetReruns(ti)
	if held {
		if !waited {
			st.emit(Effect{Kind: EffectEndStep, Step: worked})
		}
		return
	}
	t := st.s.Tasks[ti]
	if t.At+1 > int64(len(t.Line)) {
		t.State = doneState(st.s, t)
		st.forgetRunningAgent(t.ID)
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		st.tellEnded(ended)
	} else {
		t.At++
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		st.enter(t, false, carried, "", ended)
	}
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
}

// returnWork sends the work of the task at index ti back to the place returnPlace names, with
// reason for its task, counting a review round where round says so or the step runs again itself,
// telling the owner the step it left finished (ended), and ends that step's run failed, returning
// to that place (worked). For a task that implements nothing, a failure no return can take back
// (defectOf) records a defect of the issue and the task moves on, its run ending failed, returning
// nowhere; a task that attests inputs returns the inputs its failure failed instead
// (returnAttested), its run ending failed, returning nowhere, where it was not already waiting for
// attestation. Each of these comes before returnPlace.
//
// returnPlace always names a place, t.At or one before it, since a fail is a report of a step its
// task stands at; returnWork keeps target != 0 as a precondition it does not reach.
func (st *stepping) returnWork(ti int, returnTo int64, carried Handoff, reason string, round bool, ended Notice, worked StepRecord) {
	if why, ok := defectOf(st.s, st.s.Tasks[ti], returnTo); ok {
		t := st.s.Tasks[ti]
		st.recordDefect(Defect{Task: t.ID, Place: t.At, Why: why})
		worked.Result = ResultFailed
		st.moveOn(ti, carried, ended, worked)
		return
	}
	waited := st.s.Tasks[ti].Wait == WaitAttestation
	if st.returnAttested(ti, carried, round) {
		if !waited {
			worked.Result = ResultFailed
			st.emit(Effect{Kind: EffectEndStep, Step: worked})
		}
		return
	}
	t := st.s.Tasks[ti]
	target, counts := returnPlace(t, returnTo)
	if target == 0 {
		return
	}
	// A return leaves its step's wait behind, as passAttested does for a move on; otherwise the
	// settle pass would see WaitAttestation still set and move the returned task on a second time,
	// owing it at the place it just left.
	t.Wait = ""
	worked.Result, worked.ReturnedTo = ResultFailed, target
	from := t.At
	again := target == from
	t.At, t.Pass = target, t.Pass+1
	if again {
		t.Reruns++
	} else {
		t.Reruns = 0
	}
	var tells []Effect
	if round || counts {
		t, tells = countRound(st.s, t, st.s.PullRequest, from)
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	owed := len(st.effects)
	st.enter(t, true, carried, reason, ended)
	fresh, rerunTold := rerunTells(st.s, t, again)
	if fresh {
		st.freshStart(owed, t.ID)
	}
	for _, e := range tells {
		st.emit(e)
	}
	for _, e := range rerunTold {
		st.emit(e)
	}
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
}

// returnPlace is the place a fail of t's step at its place returns the work to, and whether the
// return counts a review round: returnTo, where the report names a step, not counted; else the
// first step place before t's whose step Implements (returnTarget), a return that counts a review
// round where t's own step Implements (a failed fix); else, where no such step stands before it,
// t's place itself: the step runs again, which counts a review round.
func returnPlace(t Task, returnTo int64) (int64, bool) {
	if returnTo > 0 {
		return returnTo, false
	}
	if target := returnTarget(t); target != 0 {
		return target, failedFix(t)
	}
	return t.At, true
}

// failedFix says whether t's step at its place is a fix: a step of the type implementation.
func failedFix(t Task) bool {
	step, _ := stepAt(t, t.At)
	return step.Implements
}

// resetReruns starts over the count of the runs again in a row of the step the task at index ti
// stands at (design row 4 of INFRA-3570): a pass of the step sets it to 0.
func (st *stepping) resetReruns(ti int) {
	if t := st.s.Tasks[ti]; t.Reruns != 0 {
		t.Reruns = 0
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
	}
}

// rerunTells says whether the run again of t's step begins a new session of its claim, and what it
// tells (design row 4 of INFRA-3570): where the step ran again, the deployment's RerunFreshAfter H
// is above 0 and t.Reruns reaches H, the start is fresh and the owner is told (rerun-fresh); where
// it reaches twice H, the controller is told (rerun-controller, addressed to no one). Where the
// owner works the step the controller is told at H instead, with the fresh agent's words, and
// nothing more at twice H.
func rerunTells(s State, t Task, again bool) (bool, []Effect) {
	h := s.RerunFreshAfter
	if !again || h <= 0 {
		return false, nil
	}
	step, _ := stepAt(t, t.At)
	notice := func(to, kind, why string) []Effect {
		return []Effect{{Kind: EffectNotice, Notice: Notice{To: to, Kind: kind, Task: t.ID, Place: t.At, Role: step.Role, Why: why}}}
	}
	switch {
	case t.Reruns == h && step.Owner:
		return true, notice("", NoticeRerunController, rerunFreshWords(s.Issue, t.ID, t.At, step.Role, t.Reruns))
	case t.Reruns == h:
		return true, notice(s.Owner, NoticeRerunFresh, rerunFreshWords(s.Issue, t.ID, t.At, step.Role, t.Reruns))
	case t.Reruns == 2*h && !step.Owner:
		return false, notice("", NoticeRerunController, rerunControllerWords(s.Issue, t.ID, t.At, step.Role, t.Reruns))
	}
	return false, nil
}

// freshStart marks the last start of task id among the effects from owed on (owe_task, await_agent
// or await_children) as one that begins a new session, and with it the stored start of the agent
// wait or of the wait on open children that holds it, so the start the runner later makes from
// either is fresh too (design row 4 of INFRA-3570).
func (st *stepping) freshStart(owed int, id string) {
	for i := len(st.effects) - 1; i >= owed; i-- {
		e := &st.effects[i]
		if e.Owe.Task != id || e.Kind != EffectOweTask && e.Kind != EffectAwaitAgent && e.Kind != EffectAwaitChildren {
			continue
		}
		e.Owe.Fresh = true
		if e.Kind == EffectAwaitAgent {
			st.setAgentWaitFresh(e.ID)
		}
		if e.Kind == EffectAwaitChildren {
			st.setChildrenWaitFresh(id)
		}
		return
	}
}

// oweFresh marks the last owe_task or await_agent of task id among the effects from owed on as a
// start that begins a new session, and nothing else: the copy's oweFreshFrom, which agentAvailable
// calls for the start it makes from a fresh stored wait (design row 4 of INFRA-3570).
func (st *stepping) oweFresh(owed int, id string) {
	for i := len(st.effects) - 1; i >= owed; i-- {
		if e := &st.effects[i]; e.Owe.Task == id && (e.Kind == EffectOweTask || e.Kind == EffectAwaitAgent) {
			e.Owe.Fresh = true
			return
		}
	}
}

// recordDefect records d once (LEGION, 22:33Z): while a defect of the same Task, Place and Why waits
// for its next change to start (OpenDefects), a failure that would record it again records nothing
// new; otherwise record_defect names d, and d joins OpenDefects.
func (st *stepping) recordDefect(d Defect) {
	if slices.Contains(st.s.OpenDefects, d) {
		return
	}
	st.emit(Effect{Kind: EffectRecordDefect, Defect: d})
	st.s.OpenDefects = append(slices.Clone(st.s.OpenDefects), d)
}

// defectOf is the defect a failure of t's step at its place records where no return can take its
// work back, and whether it is one: t implements nothing, its step attests (Attests), and either its
// run attests no input (attestedInputs: the issue's run does not attest, or the step reads no task
// that implements) and the report names no step, or each input the failure failed (failedInputs) is
// on main (onMain: done, with its own merge). Each is recorded as a defect of the issue, which
// starts its next change (R22), and the task goes on. A step that does not attest falls to
// returnPlace, and runs again itself.
func defectOf(s State, t Task, returnTo int64) (string, bool) {
	step, ok := stepAt(t, t.At)
	if implements(t) || !ok || !step.Attests {
		return "", false
	}
	summary := rowAt(s.Rows, t.ID, t.At, step.Role).Summary
	if len(attestedInputs(s, t, t.At)) == 0 {
		return noInputDefectWords(s.Issue, t.ID, t.At, step.Role, summary), returnTo == 0
	}
	entry, _ := entryRun(s.Runs, t.ID, t.At, step.Role)
	failed := failedInputs(s, t, t.At, entry.Entry)
	for _, id := range failed {
		if input, ok := taskOf(s.Tasks, id); !ok || !onMain(input) {
			return "", false
		}
	}
	return doneInputsDefectWords(s.Issue, t.ID, t.At, step.Role, summary, failed), len(failed) > 0
}

// enter starts t's step at the place it stands at, where the move holds no start there (holdsStart):
// a new entry of its role, given, its row's last completion cleared, an older entry's task still
// owed there withdrawn, its task owed with the report it follows and the move's reason, and the
// owner told of the step the move ended (ended). The owner's acceptance raises no entry and is owed
// no task: its run is kept, and the phase-finished notice of the move hands the architect the
// acceptance.
func (st *stepping) enter(t Task, movedBack bool, carried Handoff, reason string, ended Notice) {
	st.forgetRunningAgent(t.ID)
	if st.holdsStart(t, movedBack, carried, ended) {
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
		st.waitAgent(t, step, Owe{Claim: claim, MovedBack: movedBack, Report: carried, Reason: reason}, st.at)
		st.tellEnded(ended)
		return
	}
	st.enterReady(t, step, claim, movedBack, carried, reason, ended, false, FailedInput{})
}

// enterReady raises the entry only after the start's holds and agent wait have cleared.
func (st *stepping) enterReady(t Task, step LineStep, claim string, movedBack bool, carried Handoff, reason string, ended Notice, fromAgent bool, failed FailedInput) {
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
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At && o.Role == step.Role }, core.EntrySuperseded)
	if step.Phase == Merging && takesMergeAtMove(st.s) {
		st.takeMerge(t, step, claim, ended)
		return
	}
	if step.Phase == Merging && st.s.PullRequest.State == PullRequestMerged && st.s.PullRequest.MergedIntoIssueBase {
		st.tellEnded(ended)
		return
	}
	entry := max(highestEntry(st.s.Runs, step.Role), roleEntry(st.s.Entries, step.Role)) + 1
	st.s.Runs = putRun(st.s.Runs, Run{Task: t.ID, Place: t.At, Role: step.Role, Claim: claim, Entry: entry, MovedBack: movedBack, Given: true})
	if step.Role == Reviewer {
		st.s.Linked = withoutLinkedDecisions(st.s.Linked)
	}
	st.owe(EffectOweTask, Owe{Claim: claim, Role: step.Role, Task: t.ID, Place: t.At, Phase: step.Phase, Entry: entry,
		MovedBack: movedBack, Report: carried, Reason: reason, Failed: failed, FromAgentWait: fromAgent})
	st.rememberRunningAgent(t, step, claim)
	st.tellEnded(ended)
	if pr := st.s.PullRequest; step.Phase == Merging && pr.State == PullRequestMerged && !pr.MergedIntoIssueBase {
		st.emit(Effect{Kind: EffectTellCloseHolds, Merge: PullRequestKey{Repo: pr.Repo, Number: pr.Number}})
	}
}

// EffectTellCloseHolds has the runner tell the owner what holds the close of a merge already made
// as the issue's own, at the move into merging that owes the merger for it (the engine's
// closeMerged at startMove): each link of the issue's set that holds the close and no notice named
// yet (tellHolds), or nothing while this process's boot has not taken the links.
const EffectTellCloseHolds EffectKind = "tell_close_holds"

// EffectAwaitAgent names the start a step's busy agent holds in place of owing it: Owe as owe_task's,
// Entry 0, since no entry is raised (the engine's waitForAgent and KeepWaitedStart).
const EffectAwaitAgent EffectKind = "await_agent"

// agentBusy says whether the step of t at its place waits for its agent rather than starts (the
// engine's waitForAgent): the step's claim works the step of another task, running there with no
// wait, or another task already waits for that claim. A task with no plan rows, a merge and a step
// its owner works reserve no agent (stepAgentsAt).
func agentBusy(s State, t Task, step LineStep, claim string) bool {
	if t.ID == "" || claim == "" || step.Phase == Merging || step.Owner {
		return false
	}
	identity := agentOfStep(step, claim)
	if agentRunning(s, t.ID, identity) {
		return true
	}
	if s.RunningAgentsKnown {
		for _, w := range s.AgentWaiters {
			if w.Task != t.ID && w.Generation == s.Generation && !w.ChildrenHeld &&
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

// takesMergeAtMove says whether a move into merging takes a merge already made (the engine's
// mergeClosesAtMove): the pull request merged as the issue's own, and no link of the issue's set
// holds its close (CloseHeld), where the engine starts the merger and the issue waits in merging.
// A merge into another issue's branch starts no merger and takes nothing (the engine's
// startStandingStep): the task stands at its merge, as enter leaves it.
func takesMergeAtMove(s State) bool {
	pr := s.PullRequest
	return pr.State == PullRequestMerged && !pr.MergedIntoIssueBase && !s.CloseHeld
}

// takeMerge takes, at t's move into its merge, the merge GitHub already made: no merger is owed, t
// stands in verifying at its merge, the merger's completion is owed only where a run of the merger
// given its task stands there (the engine's mergedEntry), and the runner takes the merge after the
// owner is told of the step the move ended.
func (st *stepping) takeMerge(t Task, step LineStep, claim string, ended Notice) {
	entry, ran := entryRun(st.s.Runs, t.ID, t.At, step.Role)
	st.s.MergerOwed = ran && entry.Given
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	t.State = TaskVerifying
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.tellEnded(ended)
	st.emit(Effect{Kind: EffectTakeMerge, Step: StepRecord{Task: t.ID, Place: t.At, Role: step.Role, Claim: claim},
		Merge: PullRequestKey{Repo: st.s.PullRequest.Repo, Number: st.s.PullRequest.Number}})
}

// tellEnded tells the owner of the step a move ended, where the move ended one: a task an
// attester's failure returns ends no step of its own.
func (st *stepping) tellEnded(ended Notice) {
	if ended.Kind != "" {
		st.emit(Effect{Kind: EffectNotice, Notice: ended})
	}
}

// owe owes o's task, opens its obligation, whose episode is the owe effect's id, and keeps it in Owed
// until its delivery, its step's report or its withdrawal settles it.
func (st *stepping) owe(kind EffectKind, o Owe) {
	id := st.emit(Effect{Kind: kind, Owe: o})
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: ObligationStep, Subject: subjectOf(st.s.Issue, o.Task, o.Place, o.Role, o.Entry),
		Episode: int64(id), Owner: st.s.Owner, WorkLimit: core.DeliverBound}})
	st.s.Owed = append(slices.Clone(st.s.Owed), Owed{Effect: id, Claim: o.Claim, Task: o.Task, Place: o.Place, Role: o.Role, Entry: o.Entry})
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

func runsAt(tasks []Task, p Phase, role string) bool {
	for _, t := range tasks {
		if step, ok := stepAt(t, t.At); ok && t.State == TaskRunning && step.Phase == p && step.Role == role {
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

func stepOfRole(t Task, role string) int64 {
	for p := int64(1); p <= int64(len(t.Line)); p++ {
		if t.Line[p-1].Role == role && isStepPlace(t, p) {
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
	for p := int64(1); p < t.At && p <= int64(len(t.Line)); p++ {
		if t.Line[p-1].Implements && isStepPlace(t, p) {
			return p
		}
	}
	return 0
}

// returnRefusal is why a fail that names step n to return to from site is refused, "" where it may.
// The one task of an issue with no plan rows (ID "") has no step to name, as the engine's
// returnStep reads an unstored walk.
func returnRefusal(issue string, t Task, site int64, reported Phase, n int64) string {
	if t.ID == "" {
		return returnNoPlanWords(n, issue)
	}
	if site == 0 {
		var roles []string
		for p := int64(1); p <= int64(len(t.Line)); p++ {
			if isStepPlace(t, p) {
				roles = append(roles, t.Line[p-1].Role)
			}
		}
		return returnNoStepWords(n, t.ID, issue, reported, strings.Join(roles, " "))
	}
	sent := fmt.Sprintf("step %d (%s)", site, t.Line[site-1].Role)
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
		return returnNotBeforeWords(n, t.Line[n-1].Role, t.ID, issue, sent)
	}
	return ""
}

func ranUnreported(row Row, entry Run, claim string) bool {
	return claim != "" && row.Completed == 0 && entry.Given && !entry.BeforeWait
}

func leftItsPhase(s State, t Task, row Row, entry Run, r Report) bool {
	at := stoodAt(t)
	if r.Role == Merger && at == Verifying && s.MergerOwed {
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
	var found *Run
	for i, run := range s.Runs {
		if run.Claim == r.Claim && run.Role == r.Role && run.Entry == r.Entry && r.Entry > 0 {
			found = &s.Runs[i]
			break
		}
	}
	if found == nil {
		for i, run := range s.Runs {
			if run.Claim == r.Claim && (found == nil || run.Entry > found.Entry) {
				found = &s.Runs[i]
			}
		}
	}
	if found == nil {
		return Run{}, false
	}
	return *found, true
}

func entryRun(runs []Run, task string, place int64, role string) (Run, bool) {
	var found Run
	ran := false
	for _, run := range runs {
		if run.Task == task && run.Place == place && run.Role == role && (!ran || run.Entry > found.Entry) {
			found, ran = run, true
		}
	}
	return found, ran
}

// roleEntryRun is role's run of its highest entry on the issue, the entry of a role its task gives
// no place: equal entries prefer the later task, then the later place (record.RoleEntryRun).
func roleEntryRun(runs []Run, role string) (Run, bool) {
	var found Run
	ran := false
	for _, run := range runs {
		if run.Role == role && (!ran || cmp.Or(cmp.Compare(run.Entry, found.Entry), cmp.Compare(run.Task, found.Task), cmp.Compare(run.Place, found.Place)) > 0) {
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

func taskIndex(tasks []Task, id string) (int, bool) {
	for i, t := range tasks {
		if t.ID == id {
			return i, true
		}
	}
	return 0, false
}

func appliedOf(applied []Applied, key string) (Applied, bool) {
	for _, a := range applied {
		if a.Key == key {
			return a, true
		}
	}
	return Applied{}, false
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
