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
// while the record's pull request stood open at another head than its commit (a completion while no
// pull request lets an implementation move is refused, attestationOf), so only a pull request that
// reaches the completion's commit moves the task on, and each one that comes to stand open at another
// head is told to the owner. The task's own pull request takes the place of the state's (gatePull);
// off implementing the merger is told what the pull request now reads (A8, tellMerger, as changeOn
// tells it), so a merge of main at the merge moves its mark to the new head.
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
