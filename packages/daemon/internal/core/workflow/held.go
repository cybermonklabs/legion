package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

// pullRequestEvent resumes an implementation its completion left held: the completion was taken
// while the record held no pull request it moves on (none, or one open at another head than its
// commit; a completion on a pull request closed without merging, or merged at another head, is
// refused, attestationOf), so only a pull request that reaches the completion's commit and applies
func pullRequestEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if !s.OwnsPullRequest(p.PullRequest) {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	st.s.PullRequest = p.PullRequest
	ti, found := taskIndex(s.Tasks, p.Task)
	if !found || standing(s.Tasks[ti]) != Implementing {
		return st.s, nil
	}
	t := s.Tasks[ti]
	// A passed task holds no completion, on main or not: its own pull request's event moves nothing
	// and tells nothing (record.PhaseAt reads a passed task as done, so main's engine never raised it).
	if stepsPassed(t) {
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
	case pr.State == PullRequestClosed || pr.State == PullRequestMerged && row.Commit != pr.Head:
		if !s.Lingers {
			entry, _ := entryRun(s.Runs, t.ID, t.At, step.Role)
			ended, worked := endingOf(s, t, Implementing, row, entry)
			if onMain(t) || pr.State == PullRequestMerged {
				word, _ := handoffOf(Implementing)
				st.applyOnMain(at, ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
					Verdict: row.Verdict, Summary: row.Summary, Body: row.Report, Record: row.Record}, ended, worked, mainHead(t, pr))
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
				Verdict: row.Verdict, Summary: row.Summary, Body: row.Report, Record: row.Record}, ended, worked)
		}
	case p.Tells && pr.State == PullRequestOpen:
		st.tellPullRequestAtAnotherHead(t, row.Commit, pr)
	}
	return st.s, st.effects
}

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

// mainHead is the head that holds the work of t, a task whose work is on main, at its own pull
func mainHead(t Task, pr PullRequest) string {
	switch {
	case pr.State == PullRequestMerged:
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

func appliesImplementation(pr PullRequest) bool {
	return pr.State == PullRequestOpen || pr.State == PullRequestMerged
}
