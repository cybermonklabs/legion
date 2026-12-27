package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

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
	pr := p.PullRequest
	if t.ID != "" && Merges(t) && pr.State == PullRequestMerged && !pr.MergedIntoDefault {
		return st.s, nil
	}
	if step, ok := stepAt(t, t.At); ok && step.Phase == Merging {
		if pr.State == PullRequestMerged && pr.Number > 0 &&
			(t.ID == "" || pr.Repo == t.PullRepo && pr.Number == t.PullNumber) {
			t.PullState, t.PullHead, t.PullRepo, t.PullNumber = pr.State, pr.Head, pr.Repo, pr.Number
			if holdsTaskMerge(st.s, t) && (t.State == TaskRunning || t.State == TaskStopped) {
				st.emit(Effect{Kind: EffectTellCloseHolds, Merge: PullRequestKey{Repo: pr.Repo, Number: pr.Number}})
			} else {
				st.takeStandingMerge(t)
			}
			st.finishIssueAfterMerge()
		}
		return st.s, st.effects
	}
	if standing(t) != Implementing {
		return st.s, nil
	}
	if stepsPassed(t) {
		return st.s, nil
	}
	row := stepRow(s, t)
	step, _ := stepAt(t, t.At)
	if row.Commit == "" && row.Record == "" {
		return st.s, nil
	}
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
	st.finishIssueAfterMerge()
	return st.s, st.effects
}

func (st *stepping) endHold(ti int, reason string, worked StepRecord) {
	t := st.s.Tasks[ti]
	t.Wait = ""
	t.Pass++
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.enter(t, true, Handoff{}, reason, Notice{})
	worked.Result, worked.ReturnedTo = ResultFailed, t.At
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
}

func mainHead(t Task, pr PullRequest) string {
	switch {
	case pr.State == PullRequestMerged:
		return pr.Head
	case onMainByOwnPullRequest(t):
		return t.PullHead
	}
	return t.PassedHead
}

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

func (s State) OwnsPullRequest(pr PullRequest) bool {
	return s.PullRequest.State != "" && pr.Repo == s.PullRequest.Repo && pr.Number == s.PullRequest.Number
}

func appliesImplementation(pr PullRequest) bool {
	return pr.State == PullRequestOpen || pr.State == PullRequestMerged
}
