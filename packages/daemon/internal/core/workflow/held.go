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
// on main instead (applyOnMain). While the tree lingers, nothing ends a hold.
func pullRequestEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if !s.OwnsPullRequest(p.PullRequest) {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	st.s.PullRequest = p.PullRequest
	ti, found := taskIndex(s.Tasks, p.Task)
	if !found {
		return st.s, nil
	}
	t := s.Tasks[ti]
	// A passed task holds no completion, on main or not: its own pull request's event moves nothing
	// and tells nothing (record.PhaseAt reads a passed task as done, so main's engine never raised it).
	if stepsPassed(t) {
		return st.s, nil
	}
	if t.State == TaskRunning && grouped(t) {
		if !s.Lingers {
			st.releaseGroupImplementation(ti, p.Tells, s.AgentWaiters)
		}
	} else if t.State == TaskRunning && standing(t) == Implementing {
		st.releaseImplementation(ti, p.Tells)
	}
	return st.s, st.effects
}

func (st *stepping) releaseGroupImplementation(ti int, tells bool, inputWaiters []AgentWaiter) {
	t := st.s.Tasks[ti]
	if t.Wait == "" {
		for _, place := range groupOf(t) {
			step := t.Line[place-1]
			if step.Phase != Implementing || tookReport(t, place) {
				continue
			}
			row := rowAt(st.s.Rows, t.ID, place, step.Role)
			if row.Completed == 0 {
				continue
			}
			st.s.Tasks = putTask(st.s.Tasks, ti, memberView(st.s.Tasks[ti], place))
			take := groupTake{place: place}
			st.group = &take
			st.releaseImplementation(ti, tells)
			st.afterMemberReport(ti, t.At, inputWaiters)
			if take.reported {
				return
			}
		}
	}
	st.settleGroup(ti, inputWaiters)
}

func (st *stepping) releaseImplementation(ti int, tells bool) {
	s, t := st.s, st.s.Tasks[ti]
	// Read this member's (or ordinary step's) row and run, not another step's completion.
	row := stepRow(s, t)
	step, _ := stepAt(t, t.At)
	if row.Commit == "" && row.Record == "" {
		return
	}
	pr := s.PullRequest
	switch {
	// A pull request that can change no more holds no completion: one closed without merging, or
	// merged at another head, ends the hold as the refusal the completion would have had then. Where
	// the task's work is on main, the hold ends by applying the task's step as work on main, so no
	// task on main is sent back.
	case pr.State == PullRequestClosed || pr.State == PullRequestMerged && row.Commit != pr.Head:
		if !s.Lingers {
			entry, _ := entryRun(s.Runs, t.ID, t.At, step.Role)
			ended, worked := endingOf(s, t, Implementing, row, entry)
			if onMain(t) || mergedToMain(pr) {
				word, _ := handoffOf(Implementing)
				st.applyOnMain(st.at, ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
					Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked, mainHead(t, pr))
			} else {
				st.endHold(ti, settledPullRequestWords(t.ID, row.Commit, pr), worked)
			}
		}
	case row.Commit == pr.Head:
		if !s.Lingers && appliesImplementation(pr) {
			word, _ := handoffOf(Implementing)
			st.s.MovedAt = st.at
			entry, _ := entryRun(s.Runs, t.ID, t.At, step.Role)
			ended, worked := endingOf(s, t, Implementing, row, entry)
			st.moveOn(ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
				Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked)
		}
	case tells && pr.State == PullRequestOpen:
		st.tellPullRequestAtAnotherHead(t, row.Commit, pr)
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
	worked.Result, worked.ReturnedTo = ResultFailed, t.At
	if st.group != nil {
		// A member that waits again still stands at its place, so a later settle cannot
		// distinguish its old run from a running member. A promotion can record the
		// open run without raising an entry, so take its identity from the open run.
		st.endSelectedRuns(func(r OpenRun) bool {
			return r.Generation == st.s.Generation && r.Task == t.ID && r.Place == t.At
		}, func(r OpenRun) {
			worked.Role, worked.Claim, worked.Entry, worked.Generation = r.Role, r.Claim, r.Entry, r.Generation
		})
		st.emit(Effect{Kind: EffectEndStep, Step: worked})
		st.enterMember(t, t.At, true, Handoff{}, reason, Notice{}, false, FailedInput{}, false)
		return
	}
	t.Wait = ""
	t.Pass++
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.enter(t, true, Handoff{}, reason, Notice{})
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
