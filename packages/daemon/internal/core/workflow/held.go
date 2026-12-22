package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

// pullRequestEvent resumes an implementation its completion left held: the completion was taken
// while the record held no pull request it moves on (none, or one open at another head than its
// commit; a completion on a pull request closed without merging, or merged at another head, is
// refused, attestationOf), so only a pull request that reaches the completion's commit and applies
// it (appliesImplementation: open, or merged into any branch) moves the task on, and each one that
// comes to stand open at another head is told to the owner. A completion is held only while its
// pull request can still change: one that closes without merging (a reopen is a new pull request),
// or merges, into any branch, at another head, ends the hold as the refusal the completion would have
// had then (endHold); where the task's work is on main, it ends by applying the task's step as work
// on main instead (applyOnMain). While the tree lingers, nothing ends a hold. At a task's merge the
// task's own pull request answers its merger instead (atMergePull). A pull request that is not the
// task's own, merged to main (mergedToMain: a merge into another issue's branch is no merge of the
// issue), finishes the merge of a task at its merge that has nothing else left to merge, or asks the
// read of its branch the finish waits for (settleMergeFinish, naming that pull request): the runner
// raises it for a merge of a pull request the issue links.
func pullRequestEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if !p.Own {
		ti, found := taskIndex(s.Tasks, p.Task)
		if !found || !mergedToMain(p.PullRequest) {
			return s, nil
		}
		st := &stepping{s: s, at: at}
		st.settleMergeFinish(ti, PullRequestKey{Repo: p.PullRequest.Repo, Number: p.PullRequest.Number})
		return st.s, st.effects
	}
	st := &stepping{s: s, at: at}
	st.s.PullRequest = p.PullRequest
	ti, found := taskIndex(s.Tasks, p.Task)
	if found && standing(s.Tasks[ti]) == Merging {
		st.atMergePull(s.Tasks[ti], p.PullRequest)
		return st.s, st.effects
	}
	if !found || standing(s.Tasks[ti]) != Implementing {
		return st.s, nil
	}
	t := s.Tasks[ti]
	// A passed task whose own pull request merged to main stands as on main: its own pull request's
	// event moves nothing, since no step changes such a task except to close it.
	if onMain(t) && stepsPassed(t) {
		return st.s, nil
	}
	// The row of the step t stands at, as the settle reads it, and that step's run: another step's
	// completion moves no step.
	row := stepRow(s, t)
	step, _ := stepAt(t, t.At)
	if row.Commit == "" && row.Record == "" {
		return st.s, nil
	}
	pr := p.PullRequest
	switch {
	// A pull request that can change no more holds no completion: one closed without merging, or
	// merged at another head, ends the hold as the refusal the completion would have had then. Where
	// the task's work is on main, the hold ends by applying the task's step as work on main, so no
	// task on main is sent back. A task whose steps passed holds no completion to end (standing reads
	// a passed task at its implementation step as implementing), so its settled pull request changes
	// nothing more: ending its hold would owe its step's start again and leave it passed, which
	// the copy's one-live-start guarantee refutes (Workflow.Faults.PassedHoldEnd).
	case pr.State == PullRequestClosed || pr.State == PullRequestMerged && row.Commit != pr.Head:
		if !s.Lingers && !stepsPassed(t) {
			entry, _ := entryRun(s.Runs, t.ID, t.At, step.Role)
			ended, worked := endingOf(s, t, Implementing, row, entry)
			if onMain(t) || mergedToMain(pr) {
				word, _ := handoffOf(Implementing)
				st.applyOnMain(at, ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
					Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked, mainHead(t, pr))
			} else {
				st.endHold(ti, settledPullRequestWords(t.ID, row.Commit, pr), worked)
			}
		}
	case row.Commit == pr.Head:
		if !s.Lingers && appliesImplementation(pr) {
			word, _ := handoffOf(Implementing)
			st.s.MovedAt = at
			entry, _ := entryRun(s.Runs, t.ID, t.At, step.Role)
			ended, worked := endingOf(s, t, Implementing, row, entry)
			st.moveOn(ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
				Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked)
		}
	case p.Tells && pr.State == PullRequestOpen:
		st.tellPullRequestAtAnotherHead(t, row.Commit, pr)
	}
	return st.s, st.effects
}

// openMergeRun is the open run of t's merger at t's place, in the generation.
func openMergeRun(s State, t Task) (OpenRun, bool) {
	for _, r := range s.OpenRuns {
		if r.Task == t.ID && r.Place == t.At && r.Role == Merger && r.Generation == s.Generation {
			return r, true
		}
	}
	return OpenRun{}, false
}

// endMergeRun ends r, a merger's run whose task's own pull request merged into another issue's
// branch, as the settle ends a run that is over: the task still owed for it mooted as run end, its
// end_step stopped, and r dropped from OpenRuns.
func (st *stepping) endMergeRun(r OpenRun) {
	if r.Entry > 0 {
		st.mootOwed(func(o Owed) bool { return o.Task == r.Task && o.Role == r.Role && o.Entry == r.Entry }, core.RunEnd)
	}
	st.emit(Effect{Kind: EffectEndStep, Step: StepRecord{Task: r.Task, Place: r.Place, Role: r.Role, Claim: r.Claim,
		Entry: r.Entry, Result: ResultStopped, Generation: r.Generation}})
	var open []OpenRun
	for _, q := range st.s.OpenRuns {
		if q != r {
			open = append(open, q)
		}
	}
	st.s.OpenRuns = open
}

// atMergePull answers pr, the own pull request of t, which stands at its merge. With t's merger run
// open, pr merged into another issue's branch ends that run, and pr open gives that run pr's work
// (run_pull_request) and tells its merger, starting nothing, so one live start per agent holds. With
// none open, pr open starts the merger on it where t runs at its merge with no wait: a task that waits
// at its merge's gate has no merger yet, and the gate's release starts one. The merger's report, which
// comes before each merge, ends no run.
func (st *stepping) atMergePull(t Task, pr PullRequest) {
	if r, ok := openMergeRun(st.s, t); ok {
		switch {
		case pr.State == PullRequestMerged && pr.MergedIntoIssueBase:
			st.endMergeRun(r)
		case pr.State == PullRequestOpen:
			st.emit(Effect{Kind: EffectRunPullRequest, Step: StepRecord{Task: r.Task, Place: r.Place, Role: r.Role,
				Claim: r.Claim, Entry: r.Entry, Generation: r.Generation}, Merge: PullRequestKey{Repo: pr.Repo, Number: pr.Number}})
			st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: r.Claim, Role: Merger,
				Body: mergerNewPullWords(st.s.Issue, t.ID, pr)}})
		}
		return
	}
	if pr.State == PullRequestOpen && t.State == TaskRunning && t.Wait == "" {
		st.enter(t, false, Handoff{}, "", Notice{})
	}
}

// endHold ends the hold of the task at ti, not on main, whose held completion's pull request can
// change no more and does not hold its commit (closed without merging, or merged at another head),
// as the refusal that completion would have had then (reason, the words of that refusal). The task,
// its wait cleared and its pass count raised, enters its place again moved back, carrying no report,
// since the refusal is of the one it held, so the start of its step is owed again with reason, and
// the held run worked ends failed, returned to that place.
func (st *stepping) endHold(ti int, reason string, worked StepRecord) {
	t := st.s.Tasks[ti]
	t.Wait = ""
	t.Pass++
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.enter(t, true, Handoff{}, reason, Notice{})
	worked.Result, worked.ReturnedTo = ResultFailed, t.At
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
}

// mergedToMain says whether pr merged to main: merged, and not into another issue's branch.
func mergedToMain(pr PullRequest) bool {
	return pr.State == PullRequestMerged && !pr.MergedIntoIssueBase
}

// mainHead is the head that holds the work of t, a task whose work is on main, at its own pull
// request's event pr: the merged head where pr merged to main, else the head of its own pull request
// where that merged to main, else its passed head, which a person merged outside the pull request.
func mainHead(t Task, pr PullRequest) string {
	switch {
	case mergedToMain(pr):
		return pr.Head
	case onMainByOwnPullRequest(t):
		return t.PullHead
	}
	return t.PassedHead
}

// applyOnMain ends the hold of a task whose work is on main by applying the task's step as work on
// main (R7: no more work is asked of a merged task). The task at ti moves on as a report's move does,
// and its passed head is the head on main. A changed head clears PassedHeadOnMain; the loader
// currently leaves that field false. The held commit, on no merged head, stays in the step's row,
// the implementer's (plan.RunsAs runs only the implementer as implementing), and in the run's end
// (worked.Commit), where the close's loader reads it as an unmerged head.
func (st *stepping) applyOnMain(at core.Time, ti int, carried Handoff, ended Notice, worked StepRecord, head string) {
	st.s.MovedAt = at
	st.moveOn(ti, carried, ended, worked)
	t := st.s.Tasks[ti]
	t.PassedHeadOnMain = t.PassedHeadOnMain && head == t.PassedHead
	t.PassedHead = head
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
}

func (st *stepping) tellPullRequestAtAnotherHead(t Task, commit string, pr PullRequest) {
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticePullRequestMissing, Task: t.ID, Place: t.At,
		Why: pullRequestAtAnotherHeadWords(st.s.Issue, commit, pr, st.s.Implementer)}})
}

// letsImplementationMove is record.LetsImplementationMove: a pull request merged into another
// issue's branch is no merge of the issue.
func letsImplementationMove(pr PullRequest) bool {
	return (pr.State == PullRequestOpen || pr.State == PullRequestMerged) && !pr.MergedIntoIssueBase
}

// appliesImplementation says whether a completion at the head pr stands at applies: pr lets an
// implementation move, or it is merged, into any branch (a pull request that can change no more holds
// no completion; one at its merged head applies, one at another head is refused,
// implementsOnSettledPullRequest).
func appliesImplementation(pr PullRequest) bool {
	return letsImplementationMove(pr) || pr.State == PullRequestMerged
}
