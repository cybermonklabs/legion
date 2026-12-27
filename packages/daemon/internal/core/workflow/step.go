package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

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
		if r.Role == Merger {
			t, _ := taskOf(s.Tasks, scopeTask(s, r))
			return st.servesNoRun(t, r)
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
	site, found := ReportSiteOf(s, r)
	if !found {
		return st.refuseSpent(r, "HANDOFF_NOT_CURRENT_PHASE", noStepOfPlanWords(r.Role, s.Issue))
	}
	ti := site.Task
	t := s.Tasks[ti]
	if t.State == TaskPassed {
		return st.refuseSpent(r, "HANDOFF_NOT_CURRENT_PHASE", passedWords(t.ID, s.Issue))
	}
	stands := standing(t)
	place, row, entry, ran := site.Place, site.Row, site.Entry, site.Ran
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
	if superseding := supersedingEntry(s.Owed, t.ID, place, r.Role, checked.Entry); Superseded(superseding, checked.Entry) {
		return st.refuse(409, "HANDOFF_RUN_SUPERSEDED", runSupersededWords(s.Issue, r.Role, stands, checked.Entry, superseding))
	}
	step, hasStep := stepAt(t, place)
	merging := r.Role == Merger && hasStep && step.Phase == Merging
	checkStale := r.Entry != 0 && checked.Entry != 0 && r.Entry != checked.Entry
	if checkStale && merging {
		checkStale = false
		if r.Entry < checked.Entry {
			older, known := runAtEntry(s.Runs, r)
			checkStale = known && older.Task == t.ID && older.Place == place || !known && len(s.Tasks) == 1
		}
	}
	if checkStale {
		switch {
		case !runsAt(s, stands, r.Role):
			return st.refuse(409, "HANDOFF_NOT_CURRENT_PHASE", notCurrentPhaseWords(r.Role, stands, s.Issue))
		case r.Entry > checked.Entry:
			return st.refuse(409, "HANDOFF_STALE_ENTRY", unraisedEntryWords(s.Issue, r.Role, stands, checked.Entry, r.Entry))
		}
		word, _ := handoffOf(stands)
		if clause := behindClause(word != "", r.Commit, s.PullRequest.Head, checked.MovedBack); clause != "" {
			if i, ok := freeTaskAt(s.Tasks, checked.Task, checked.Place); ok {
				step, _ := stepAt(s.Tasks[i], checked.Place)
				owe := Owe{Claim: r.Claim, Role: checked.Role, Task: checked.Task, Place: checked.Place, Phase: step.Phase, Entry: checked.Entry, MovedBack: checked.MovedBack}
				if owes(s.Owed, r.Claim, checked) {
					owe.Resent = true
					st.emit(Effect{Kind: EffectOweEntry, Owe: owe})
				} else {
					st.owe(EffectOweEntry, owe)
				}
			}
			return st.refuse(409, "HANDOFF_STALE_ENTRY", staleEntryWords(s.Issue, r.Role, stands, checked.Entry, r.Entry, clause))
		}
	}
	if merging && (r.Entry != 0 && r.Entry != checked.Entry || r.Entry == 0 && !sameMergerRun(s, r, checked)) {
		return st.refuse(409, "HANDOFF_NOT_CURRENT_STEP", notCurrentStepWords(r.Role, t.ID, s.Issue, t.At, stands))
	}
	reported := reportedPhase(s, r, stands)
	if reported == stands && !reportPlaced(s, t, place, r) {
		return st.refuse(409, "HANDOFF_NOT_CURRENT_STEP", notCurrentStepWords(r.Role, t.ID, s.Issue, t.At, stands))
	}
	ofStanding := place == rolePlace(t, r.Role)
	current := ofStanding && reported == stands
	if !current && !leftItsPhase(s, t, row, entry, r) {
		words := notCurrentPhaseWords(r.Role, stands, s.Issue)
		if !ofStanding {
			words = leftStepWords(r.Role, place, t.ID, s.Issue, t.At)
		}
		return st.refuseSpent(r, "HANDOFF_NOT_CURRENT_PHASE", words)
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
	lateReview := current && lateReviewReport(s, t, row, entry, r)
	endedHere := current && !lateReview && entry.Ended
	var lateFailed []string
	if !current || lateReview || endedHere {
		lateFailed = lateFailureOfMain(s, t, row, entry, r)
	}
	var kept []Attestation
	if len(lateFailed) == 0 {
		var code, words string
		kept, code, words = attestationOf(s, t, row, entry, r, current, lateReview)
		if code != "" {
			return st.refuse(409, code, words)
		}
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
	if len(lateFailed) != 0 {
		row.Verdict = VerdictFail
	}
	row.Record, row.Version, row.Report, row.Session = r.Record, r.Version, r.Body, r.Session
	row.Completed, row.FailedTasks = at, slices.Clone(r.FailedTasks)
	row.MainFailureRecorded, row.MainFailureNoRun = false, false
	row.MainFailureEntry, row.MainFailureAttempt = 0, 0
	if endsRetro {
		row.Rating, row.Reason = r.Rating, r.Reason
	}
	st.s.Rows = putRow(st.s.Rows, row)
	st.s.MovedAt = at
	st.closeOwed(func(o Owed) bool {
		return o.Task == entry.Task && o.Place == entry.Place && o.Role == r.Role && o.Entry == entry.Entry
	}, core.Advanced)
	if len(lateFailed) != 0 {
		st.recordDefectsOnMain(t, row, lateFailed)
	} else if current && s.Attests {
		st.keepAttestations(kept)
	}
	if !current || endedHere && len(lateFailed) != 0 {
		if r.Role == Merger && owesMerger(s, t, entry, rowAt(s.Rows, t.ID, place, Merger)) {
			st.mergerCompleted(r, entry)
		}
		st.reportEndedStep(entry, row)
		if len(lateFailed) == 0 {
			st.settleAttestations()
		}
		st.finishIssueAfterMerge()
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
		st.reportEndedStep(entry, row)
		st.settleAttestations()
		return st.s, st.effects
	}
	for i := range st.s.Rows {
		prior := &st.s.Rows[i]
		if prior.Task == t.ID && prior.Place < t.At && prior.MainFailureRecorded {
			prior.MainFailureRecorded, prior.MainFailureNoRun = false, false
			prior.MainFailureEntry, prior.MainFailureAttempt = 0, 0
		}
	}
	ended, worked := endingOf(s, t, stands, row, entry)
	pr := s.PullRequest
	var heldForPullRequest bool
	switch stands {
	case Planning, Retro:
		st.moveOn(ti, carried, ended, worked)
	case Implementing:
		if appliesImplementation(pr) || entry.StartCommit != "" && strings.EqualFold(entry.StartCommit, r.Commit) {
			st.moveOn(ti, carried, ended, worked)
		} else {
			heldForPullRequest = true
		}
	case Testing, StepPhase:
		if stands == StepPhase {
			st.s.Rows = putRow(st.s.Rows, reviewedHead(row, entry, r))
		}
		switch r.Verdict {
		case VerdictPass:
			st.moveOn(ti, carried, ended, worked)
		case VerdictFail:
			if st.recordMergedDefects(t, row) {
				st.goesOnFailed(ti, carried, ended, worked)
			} else {
				st.returnWork(ti, r.ReturnTo, carried, "", ended, worked)
			}
		}
	case Reviewing:
		switch {
		case st.recordMergedDefects(t, row):
			st.goesOnFailed(ti, carried, ended, worked)
		case onMain(t) && len(namedFailed(st.s, t, row)) > 0:
			st.returnWork(ti, 0, carried, "", ended, worked)
		default:
			st.settleRound(ti, row, before, at, carried, ended, worked)
		}
	}
	if stands == Retro && r.Rating != 0 {
		st.emit(Effect{Kind: EffectRateRetro, Step: StepRecord{Task: t.ID, Place: t.At, Role: worked.Role, Claim: row.Claim,
			Entry: entry.Entry, Rating: r.Rating, Reason: r.Reason}})
	}
	st.settleAttestations()
	st.finishIssueAfterMerge()
	if heldForPullRequest {
		st.emit(Effect{Kind: EffectRefuse, Refuse: Refusal{Status: 409, Code: "HANDOFF_NO_PULL_REQUEST", Words: heldForPullRequestWords(s.Issue, t.ID, r.Commit)}})
	}
	return st.s, st.effects
}

func heldForPullRequestWords(issue, task, commit string) string {
	of := "task " + task
	if task == "" {
		of = issue
	}
	return fmt.Sprintf("no pull request of %s is open or merged at this completion's commit %s, so its step has not ended; the report is kept. "+
		"The step ends when Dispatch records a pull request of %s open or merged at %s: push %s to its branch and open the pull request, then end this turn. "+
		"A change that needs no commit ends its step when its report names the commit its work started from.", of, commit, of, commit, commit)
}

func (st *stepping) reportEndedStep(entry Run, row Row) {
	if row.Record != "" {
		st.emit(Effect{Kind: EffectReportStep, Step: StepRecord{Task: entry.Task, Place: entry.Place, Role: row.Role, Claim: row.Claim,
			Entry: entry.Entry, Record: row.Record}})
	}
}

func endingOf(s State, t Task, stands Phase, row Row, entry Run) (Notice, StepRecord) {
	ending, _ := stepAt(t, t.At)
	ended := Notice{To: s.Owner, Kind: NoticePhaseFinished, Task: t.ID, Place: t.At, Role: ending.Role, Phase: stands,
		Summary: row.Summary, Verdict: row.Verdict}
	endCommit := row.Commit
	if stands == Reviewing && row.Decision.State != "" {
		endCommit = row.Decision.Head
	}
	return ended, StepRecord{Task: t.ID, Place: t.At, Role: ending.Role, Claim: row.Claim, Entry: entry.Entry,
		Record: row.Record, Commit: endCommit}
}

func (st *stepping) moveOn(ti int, carried Handoff, ended Notice, worked StepRecord) {
	if worked.Result == "" {
		worked.Result = ResultPassed
	}
	waited := st.s.Tasks[ti].Wait == WaitAttestation
	if st.passAttested(ti) {
		if !waited {
			st.emit(Effect{Kind: EffectEndStep, Step: worked})
		}
		return
	}
	t := st.s.Tasks[ti]
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At }, core.NoLongerWanted)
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

func (st *stepping) goesOnFailed(ti int, carried Handoff, ended Notice, worked StepRecord) {
	worked.Result = ResultFailed
	st.moveOn(ti, carried, ended, worked)
}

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
	if onMain(t) {
		row := rowAt(st.s.Rows, t.ID, t.At, worked.Role)
		st.recordNamedMergedDefects(t, row, []string{t.ID})
		st.goesOnFailed(ti, carried, ended, worked)
		return
	}
	target := returnPlace(t, returnTo)
	if target == 0 {
		return
	}
	if target != t.At {
		st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At }, core.NoLongerWanted)
	}
	t.Wait = ""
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

func (st *stepping) enter(t Task, movedBack bool, carried Handoff, reason string, ended Notice) {
	st.enterFresh(t, movedBack, carried, reason, ended, false)
}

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
		return
	}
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

func (st *stepping) enterReady(t Task, step LineStep, claim string, movedBack bool, carried Handoff, reason string, ended Notice, fromAgent bool, failed FailedInput, fresh bool) {
	if !fromAgent {
		st.mootAgentTask(t.ID, core.EntrySuperseded)
	}
	if !fromAgent {
		if row, stands := enteredRow(st.s, t, step); stands {
			st.s.Rows = putRow(st.s.Rows, row)
		}
	} else if step.Role == Reviewer {
		if row, stands := rowOf(st.s.Rows, t.ID, t.At, step.Role); stands && !row.Decision.Person && row.Decision.State != "" {
			row.Decision = ReviewDecision{}
			st.s.Rows = putRow(st.s.Rows, row)
		}
	}
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At && o.Role == step.Role }, core.EntrySuperseded)
	if step.Phase == Merging && takesMergeAtMove(st.s, t) {
		st.takeMerge(t, step, claim, ended)
		return
	}
	if step.Phase == Merging && finishesUnchanged(st.s, t) {
		st.finishUnchanged(t, step, ended)
		return
	}
	entry := max(highestEntry(st.s.Runs, step.Role), roleEntry(st.s.Entries, step.Role)) + 1
	st.s.Runs = putRun(st.s.Runs, Run{Task: t.ID, Place: t.At, Role: step.Role, Claim: claim, Entry: entry, MovedBack: movedBack, Given: true})
	if step.Role == Reviewer {
		st.s.Linked = withoutLinkedDecisions(st.s.Linked)
	}
	st.owe(EffectOweTask, Owe{Claim: claim, Role: step.Role, Task: t.ID, Place: t.At, Phase: step.Phase, Entry: entry,
		MovedBack: movedBack, Report: carried, Reason: reason, Failed: failed, FromAgentWait: fromAgent, Fresh: fresh})
	st.rememberRunningAgent(t, step, claim)
	st.tellEnded(ended)
	if step.Phase == Merging && onMainByOwnPullRequest(t) {
		st.emit(Effect{Kind: EffectTellCloseHolds, Merge: PullRequestKey{Repo: t.PullRepo, Number: t.PullNumber}})
	}
}

const EffectTellCloseHolds EffectKind = "tell_close_holds"

const EffectAwaitAgent EffectKind = "await_agent"

func agentBusyUnder(s State, t Task, step LineStep, claim string, identity agentIdentity) bool {
	if t.ID == "" || claim == "" || step.Owner || step.Phase == Merging && takesMergeAtMove(s, t) {
		return false
	}
	if agentHoldsStep(s, t, step, identity) {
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

func agentBusy(s State, t Task, step LineStep, claim string) bool {
	return agentBusyUnder(s, t, step, claim, agentOfStep(step, claim))
}

func startBusy(s State, t Task, step LineStep, claim string) bool {
	return agentBusyUnder(s, t, step, claim, startIdentity(s, t, step, claim))
}

func takesMergeAtMove(s State, t Task) bool {
	return onMainByOwnPullRequest(t) && !holdsTaskMerge(s, t)
}

func holdsTaskMerge(s State, t Task) bool {
	return s.CloseHeld && !slices.ContainsFunc(s.Tasks, func(other Task) bool {
		return other.ID != t.ID && Merges(other)
	})
}

func (st *stepping) takeMerge(t Task, step LineStep, claim string, ended Notice) {
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	t.State, t.Wait = TaskDone, ""
	st.mootAgentTask(t.ID, core.RunEnd)
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.forgetRunningAgent(t.ID)
	st.s.MergerOwed = mergerOwed(st.s)
	st.tellEnded(ended)
	st.emit(Effect{Kind: EffectTakeMerge, Step: StepRecord{Task: t.ID, Place: t.At, Role: step.Role, Claim: claim},
		Merge: PullRequestKey{Repo: t.PullRepo, Number: t.PullNumber}, MergeEarly: true})
	st.finishIssueAfterMerge()
}

func (st *stepping) tellEnded(ended Notice) {
	if ended.Kind != "" {
		st.emit(Effect{Kind: EffectNotice, Notice: ended})
	}
}

func (st *stepping) owe(kind EffectKind, o Owe) {
	id := st.emit(Effect{Kind: kind, Owe: o})
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: ObligationStep, Subject: SubjectOf(st.s.Issue, o.Task, o.Place, o.Role, o.Entry),
		Episode: int64(id), Owner: st.s.Owner, WorkLimit: core.DeliverBound}})
	st.s.Owed = append(slices.Clone(st.s.Owed), Owed{Effect: id, Claim: o.Claim, Task: o.Task, Place: o.Place, Role: o.Role, Entry: o.Entry})
}

func (st *stepping) closeOwed(match func(Owed) bool, outcome core.Outcome) {
	var kept []Owed
	for _, o := range st.s.Owed {
		if !match(o) {
			kept = append(kept, o)
			continue
		}
		st.emit(Effect{Kind: EffectClose, Close: core.Close{Kind: ObligationStep, Subject: SubjectOf(st.s.Issue, o.Task, o.Place, o.Role, o.Entry),
			Episode: int64(o.Effect), Outcome: outcome}})
	}
	if len(kept) != len(st.s.Owed) {
		st.s.Owed = kept
	}
}

func (st *stepping) mootOwed(match func(Owed) bool, by core.Withdrawal) {
	var kept []Owed
	for _, o := range st.s.Owed {
		if !match(o) {
			kept = append(kept, o)
			continue
		}
		st.emit(Effect{Kind: EffectMoot, Moot: core.Moot{Kind: ObligationStep, Subject: SubjectOf(st.s.Issue, o.Task, o.Place, o.Role, o.Entry),
			Episode: int64(o.Effect), By: by}})
	}
	if len(kept) != len(st.s.Owed) {
		st.s.Owed = kept
	}
}

func SubjectOf(issue, task string, place int64, role string, entry int64) string {
	return fmt.Sprintf("%s/%s/%d/%s/%d", issue, task, place, role, entry)
}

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
	case TaskStopped:
		return Held
	case TaskAwaitingChildren:
		return AwaitingChildren
	case TaskVerifying:
		return Verifying
	}
	return Done
}

func runsStep(s State, t Task, place int64, step LineStep) bool {
	run, _ := entryRun(s.Runs, t.ID, place, step.Role)
	return t.Wait != WaitAgent && supersedingEntry(s.Owed, t.ID, place, step.Role, run.Entry) == run.Entry
}

func runsAt(s State, p Phase, role string) bool {
	for _, t := range s.Tasks {
		if step, ok := stepAt(t, t.At); ok && t.State == TaskRunning && step.Phase == p && step.Role == role && runsStep(s, t, t.At, step) {
			return true
		}
	}
	return false
}

func workingRoles(tasks []Task, p Phase) []string {
	var roles []string
	for _, u := range tasks {
		if step, ok := stepAt(u, u.At); ok && u.State == TaskRunning && step.Phase == p {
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

func reportPlace(s State, t Task, r Report) int64 {
	if r.Task == t.ID && isStepPlace(t, r.Place) && t.Line[r.Place-1].Role == r.Role {
		return r.Place
	}
	place := rolePlace(t, r.Role)
	if own, ok := runAtEntry(s.Runs, r); ok && own.Task == t.ID && own.Place != place {
		if step, ok := stepAt(t, own.Place); ok && step.Role == r.Role {
			return own.Place
		}
	}
	return place
}

func runAtEntry(runs []Run, r Report) (Run, bool) {
	if r.Claim == "" || r.Entry <= 0 {
		return Run{}, false
	}
	for _, run := range runs {
		if run.Claim == r.Claim && run.Role == r.Role && run.Entry == r.Entry {
			return run, true
		}
	}
	return Run{}, false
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
	at := standing(t)
	if r.Role == Merger && (at == Verifying || at == Done) {
		return owesMerger(s, t, entry, row) && entry.Claim == r.Claim && ranUnreported(row, entry, r.Claim)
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

func reportedRun(s State, r Report) (Run, bool) {
	if r.Claim == "" {
		return Run{}, false
	}
	if run, ok := runAtEntry(s.Runs, r); ok {
		return run, true
	}
	var found *Run
	for i, run := range s.Runs {
		if run.Claim == r.Claim && (found == nil || run.Entry > found.Entry) {
			found = &s.Runs[i]
		}
	}
	if found == nil {
		return Run{}, false
	}
	return *found, true
}

func ActivePlace(t Task, task string, place int64) bool {
	return task == t.ID && place >= 1 && place == t.At
}

type ReportPlace struct {
	Task     Task
	Place    int64
	RunsStep bool
	Own      bool
	RunTask  string
	RunPlace int64
}

func ReportPlaced(p ReportPlace) bool {
	t := p.Task
	return !ActivePlace(t, t.ID, t.At) ||
		ActivePlace(t, t.ID, p.Place) && p.RunsStep && (!p.Own || ActivePlace(t, p.RunTask, p.RunPlace))
}

func Superseded(superseding, entry int64) bool {
	return superseding > entry
}

func StepStands(p ReportPlace, superseding, entry int64) bool {
	return !Superseded(superseding, entry) && ReportPlaced(p)
}

func reportPlaced(s State, t Task, place int64, r Report) bool {
	step, ok := stepAt(t, place)
	run, found := reportedRun(s, r)
	return ReportPlaced(ReportPlace{Task: t, Place: place, RunsStep: !ok || runsStep(s, t, place, step),
		Own: found && run.Role == r.Role, RunTask: run.Task, RunPlace: run.Place})
}

func ownRunOn(s State, r Report, task string) (Run, bool) {
	if run, ok := reportedRun(s, r); ok && run.Task == task && run.Role == r.Role {
		return run, true
	}
	return Run{}, false
}

type ReportSite struct {
	Task  int
	Place int64
	Row   Row
	Entry Run
	Ran   bool
}

func ReportSiteOf(s State, r Report) (ReportSite, bool) {
	ti, found := taskIndex(s.Tasks, scopeTask(s, r))
	if !found {
		return ReportSite{}, false
	}
	t := s.Tasks[ti]
	place := reportPlace(s, t, r)
	var entry Run
	var ran bool
	rowPlace := place
	if place == 0 {
		if entry, ran = ownRunOn(s, r, t.ID); ran {
			rowPlace = entry.Place
		}
	} else {
		entry, ran = entryRun(s.Runs, t.ID, place, r.Role)
	}
	return ReportSite{Task: ti, Place: place, Row: rowAt(s.Rows, t.ID, rowPlace, r.Role), Entry: entry, Ran: ran}, true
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

func supersedingEntry(owed []Owed, task string, place int64, role string, entry int64) int64 {
	high := entry
	for _, o := range owed {
		if o.Task == task && o.Place == place && o.Role == role && o.Entry > high {
			high = o.Entry
		}
	}
	return high
}

func scopeTask(s State, r Report) string {
	if len(s.Tasks) == 1 && s.Tasks[0].ID == "" {
		return ""
	}
	if r.Task != "" {
		return r.Task
	}
	if r.Role == Merger {
		if run, found := runAtEntry(s.Runs, r); found {
			return run.Task
		}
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
	if r.OwnClaim {
		for _, t := range s.Tasks {
			if slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Phase == Merging }) {
				return t.ID
			}
		}
	}
	return ""
}

func freeTaskAt(tasks []Task, id string, place int64) (int, bool) {
	i, ok := taskIndex(tasks, id)
	return i, ok && tasks[i].State == TaskRunning && tasks[i].Wait == "" && tasks[i].At == place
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

func put[T any](list []T, v T, compare func(T, T) int) []T {
	i, found := slices.BinarySearchFunc(list, v, compare)
	out := slices.Clone(list)
	if found {
		out[i] = v
		return out
	}
	return slices.Insert(out, i, v)
}
