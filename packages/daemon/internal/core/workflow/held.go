package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

// pullRequestEvent resumes an implementation its completion left held: the completion was taken
// while the record held no pull request it moves on, so only a pull request that reaches the
// completion's commit moves the task on, and each one that comes to stand open at another head is
// told to the owner.
func pullRequestEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if !ownPullRequest(s, p.PullRequest) {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	st.s.PullRequest = p.PullRequest
	ti, found := taskIndex(s.Tasks, p.Task)
	if !found || standing(s.Tasks[ti]) != Implementing {
		return st.s, nil
	}
	t := s.Tasks[ti]
	row := rowAt(s.Rows, t.ID, rolePlace(t, Implementer), Implementer)
	if row.Commit == "" && row.Record == "" {
		return st.s, nil
	}
	pr := p.PullRequest
	switch {
	case row.Commit == pr.Head:
		if !s.Lingers && letsImplementationMove(pr) {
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
