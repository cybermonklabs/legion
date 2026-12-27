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
		pr.Approval, pr.ResetWhy = Approval{}, why
	}
	return pr
}

// pullRequestEvent resumes an implementation its completion left held: the completion was taken
// while the record held no pull request it moves on (none, or one open at another head than its
// commit; a completion on a pull request closed without merging, or merged at another head, is
// refused, attestationOf), so only a pull request that reaches the completion's commit and applies
// it (appliesImplementation: open, or merged into any branch) moves the task on, and each one that
<<<<<<< HEAD
// comes to stand open at another head is told to the owner. The task's own pull request takes the
// place of the state's (gatePull); off implementing the merger is told what the pull request now
// reads (A8, tellMerger, as changeOn tells it), so a merge of main at the merge moves its mark to the
// new head. A completion is held only while its pull request can still change: one that closes
// without merging (a reopen is a new pull request), or merges, into any branch, at another head, ends
// the hold as the refusal the completion would have had then (endHold); where the task's work is on
// main, it ends by applying the task's step as work on main instead (applyOnMain). While the tree
// lingers, nothing ends a hold.
||||||| merged common ancestors
// comes to stand open at another head is told to the owner. A completion is held only while its
// pull request can still change: one that closes without merging (a reopen is a new pull request),
// or merges, into any branch, at another head, ends the hold as the refusal the completion would have
// had then (endHold); where the task's work is on main, it ends by applying the task's step as work
// on main instead (applyOnMain). While the tree lingers, nothing ends a hold.
=======
// comes to stand open at another head is told to the owner. A completion is held only while its
// pull request can still change: one that closes without merging (a reopen is a new pull request),
// or merges, into any branch, at another head, ends the hold as the refusal the completion would have
// had then (endHold); where the task's work is on main, it ends by applying the task's step as work
// on main instead (applyOnMain). While the tree lingers, nothing ends a hold.
// For an existing pull request, the event can also decide a completed review whose report arrived
// before GitHub's decision.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
func pullRequestEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if !s.OwnsPullRequest(p.PullRequest) {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	st.s.PullRequest = gatePull(s.PullRequest, p)
	ti, found := taskIndex(s.Tasks, p.Task)
	if !found {
		return st.s, nil
	}
<<<<<<< HEAD
	if standing(s.Tasks[ti]) != Implementing {
		st.tellMerger(ti)
		return st.s, st.effects
	}
||||||| merged common ancestors
=======
	if s.Tasks[ti].PullRequestWork {
		st.settleReportedPullRequestReview(ti)
		return st.s, st.effects
	}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	t := s.Tasks[ti]
	// A passed task holds no completion, on main or not: its own pull request's event moves nothing
	// and tells nothing (record.PhaseAt reads a passed task as done, so main's engine never raised it).
	if stepsPassed(t) {
		return st.s, nil
	}
	stands := standing(t)
	if stands != Implementing && stands != StepPhase {
		return st.s, nil
	}
	row := stepRow(s, t)
	if !implementationCompletion(t, stands, row.Verdict) || row.Commit == "" && row.Record == "" {
		return st.s, nil
	}
	step, _ := stepAt(t, t.At)
	pr := p.PullRequest
	switch {
	// A pull request that can change no more holds no completion: one closed without merging, or
	// merged at another head, ends the hold as the refusal the completion would have had then. Where
	// the task's work is on main, the hold ends by applying the task's step as work on main, so no
	// task on main is sent back.
	case pr.State == PullRequestClosed || pr.State == PullRequestMerged && row.Commit != pr.Head:
		if !s.Lingers {
			entry, _ := entryRun(s.Runs, t.ID, t.At, step.Role)
			ended, worked := endingOf(s, t, stands, row, entry)
			if onMain(t) || mergedToMain(pr) {
				word, _ := handoffOf(stands)
				st.applyOnMain(at, ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
					Verdict: row.Verdict, Summary: row.Summary, Body: row.Report, Record: row.Record}, ended, worked, mainHead(t, pr))
			} else {
				st.endHold(ti, settledPullRequestWords(t.ID, row.Commit, pr), worked)
			}
		}
	case row.Commit == pr.Head:
		if !s.Lingers && appliesImplementation(pr) {
			word, _ := handoffOf(stands)
			st.s.MovedAt = at
			entry, _ := entryRun(s.Runs, t.ID, t.At, step.Role)
			ended, worked := endingOf(s, t, stands, row, entry)
			st.moveOn(ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
				Verdict: row.Verdict, Summary: row.Summary, Body: row.Report, Record: row.Record}, ended, worked)
		}
	case p.Tells && pr.State == PullRequestOpen:
		st.tellPullRequestAtAnotherHead(t, stands, row, pr, false)
	}
	return st.s, st.effects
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
// and its passed head is the head on main. The completion's commit stays in the step
// row and run end so the close's loader can read it as an unmerged head.
func (st *stepping) applyOnMain(at core.Time, ti int, carried Handoff, ended Notice, worked StepRecord, head string) {
	st.s.MovedAt = at
	st.moveOn(ti, carried, ended, worked)
	t := st.s.Tasks[ti]
	t.PassedHeadOnMain = t.PassedHeadOnMain && head == t.PassedHead
	t.PassedHead = head
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
}

func (st *stepping) tellPullRequestAtAnotherHead(t Task, stands Phase, row Row, pr PullRequest, unread bool) {
	worker := claimOf(st.s, t, t.At)
	if stands == Implementing && st.s.Implementer != "" {
		worker = st.s.Implementer
	}
	if worker == "" {
		worker = row.Claim
	}
	why := pullRequestAtAnotherHeadWords(st.s.Issue, t.ID, row, pr, worker, stands == Implementing, unread)
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticePullRequestMissing, Task: t.ID, Place: t.At, Why: why}})
}

// OwnsPullRequest says whether pr, a pull request event's, is the task's own pull request: the one
// the loader read into s.PullRequest (State "" is none), by Repo and Number. The event carries the
// stored row (workflowcore's Events.PullRequest), and the loader reads the same row, so both name the
// repository as the record does, and this is identity.
func (s State) OwnsPullRequest(pr PullRequest) bool {
	return s.PullRequest.State != "" && pr.Repo == s.PullRequest.Repo && pr.Number == s.PullRequest.Number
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
