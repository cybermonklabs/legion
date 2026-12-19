package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

// gatePull is the task's own pull request as the implementing gate's own event leaves it
// (INFRA-3570 spec v117, R13; the owner's answer to D7; the copy's gatePull): the pull request the
// event carries, with the fields the core alone writes kept from old (its approval, why it last
// reset, the merger's mark and the reviews it consumed, as changeOn keeps them), and its approval set
// to no, with why, where the change is a reset event (resetBy). No step goes stale here: the task
// returns through its review.
func gatePull(old PullRequest, p PullRequestEvent) PullRequest {
	pr := p.PullRequest
	pr.Approval, pr.ResetWhy, pr.MergerTold, pr.SeenAt, pr.SeenID = old.Approval, old.ResetWhy, old.MergerTold, old.SeenAt, old.SeenID
	if why, _, ok := resetBy(ownEvent{old: old, new: pr, work: p.NewWork}); ok && old.Approval.Yes {
		pr.Approval.Yes, pr.ResetWhy = false, why
	}
	return pr
}

// pullRequestEvent resumes an implementation its completion left held: the completion was taken
// while the record held no pull request it moves on (none, or one open at another head than its
// commit; a completion on a pull request closed without merging, or merged at another head, is
// refused, attestationOf), so only a pull request that reaches the completion's commit and applies
// it (appliesImplementation: open, or merged into any branch) moves the task on, and each one that
// comes to stand open at another head is told to the owner. The task's own pull request takes the
// place of the state's (gatePull); off implementing the merger is told what the pull request now
// reads (A8, tellMerger, as changeOn tells it), so a merge of main at the merge moves its mark to the
// new head. A completion is held only while its pull request can still change: one that closes
// without merging (a reopen is a new pull request), or merges, into any branch, at another head, ends
// the hold as the refusal the completion would have had then (endHold, LEGION 2026-12-18 16:29Z and
// 17:48Z); where the task's work is on main, it ends by applying the task's step as work on main
// instead (applyOnMain, 20:12Z). While the tree lingers, nothing ends a hold.
func pullRequestEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if !ownPullRequest(s, p.PullRequest) {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	st.s.PullRequest = gatePull(s.PullRequest, p)
	ti, found := taskIndex(s.Tasks, p.Task)
	if !found {
		return st.s, nil
	}
	if standing(s.Tasks[ti]) != Implementing {
		st.tellMerger(ti)
		return st.s, st.effects
	}
	t := s.Tasks[ti]
	// A passed task whose own pull request merged to main stands as on main: its own pull request's
	// event moves nothing (LEGION 2026-12-17 22:52Z, INFRA-3570: no step changes such a task except to
	// close it).
	if onMain(t) && stepsPassed(t) {
		return st.s, nil
	}
	row := rowAt(s.Rows, t.ID, rolePlace(t, Implementer), Implementer)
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
	// nothing more: ending its hold would owe its implementer's start again and leave it passed, which
	// the copy's one-live-start guarantee refutes (Workflow.Faults.PassedHoldEnd).
	case pr.State == PullRequestClosed || pr.State == PullRequestMerged && row.Commit != pr.Head:
		if !s.Lingers && !stepsPassed(t) {
			entry, _ := entryRun(s.Runs, t.ID, row.Place, Implementer)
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
			entry, _ := entryRun(s.Runs, t.ID, row.Place, Implementer)
			ended, worked := endingOf(s, t, Implementing, row, entry)
			st.moveOn(ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
				Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked)
		}
	case p.Tells && pr.State == PullRequestOpen:
		st.tellPullRequestAtAnotherHead(t, row.Commit, pr)
	}
	return st.s, st.effects
}

// endHold is LEGION's rulings of 2026-12-18 16:29Z and 17:48Z (INFRA-3570): a held completion's pull
// request that can change no more and does not hold its commit (closed without merging, or merged at
// another head) ends the hold of the task at ti, not on main, as the refusal that completion would
// have had then (reason, the words of that refusal). The task, its wait cleared and its pass count
// raised, enters its place again moved back, carrying no report, since the refusal is of the one it
// held, so the implementer's start is owed again with reason, and the held run worked ends failed,
// returned to that place.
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

// applyOnMain is LEGION's ruling of 2026-12-18 20:12Z (INFRA-3570): the hold of a task whose work is
// on main ends by applying the task's step as work on main (R7: no more work is asked of a merged
// task, LEGION 15:49Z). The task at ti moves on as a report's move does, and its passed head is the
// head on main. The loader computes PassedHeadOnMain at the passed head, so where that head moves the
// fact falls, as passAttested drops it, until the next load reads it again (the copy's applyOnMain,
// Step.lean). The held commit, on no merged head, stays in the implementer's row and the run's end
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

// ownPullRequest says whether pr, a pull request event's, is the task's own pull request: the one
// the loader read into s.PullRequest (State "" is none), by Repo and Number. The loader spells the
// two alike where the configured renames name one repository, so this is identity.
func ownPullRequest(s State, pr PullRequest) bool {
	return s.PullRequest.State != "" && pr.Repo == s.PullRequest.Repo && pr.Number == s.PullRequest.Number
}

// letsImplementationMove is record.LetsImplementationMove: a pull request merged into another
// issue's branch is no merge of the issue.
func letsImplementationMove(pr PullRequest) bool {
	return (pr.State == PullRequestOpen || pr.State == PullRequestMerged) && !pr.MergedIntoIssueBase
}

// appliesImplementation says whether a completion at the head pr stands at applies: pr lets an
// implementation move, or it is merged, into any branch (LEGION's ruling of 2026-12-18 15:40Z: a
// pull request that can change no more holds no completion; one at its merged head applies, one at
// another head is refused, implementsOnSettledPullRequest).
func appliesImplementation(pr PullRequest) bool {
	return letsImplementationMove(pr) || pr.State == PullRequestMerged
}
