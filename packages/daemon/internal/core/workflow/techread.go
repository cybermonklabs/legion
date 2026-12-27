package workflow

import "cmp"

// Read the head's merge state after an approval on a confirmed conflict: the resulting
// evidence decides whether the base must be merged before GitHub can run the checks.
func technicalReadOwed(s State, t Task, row Row) bool {
	return !s.OutOfWorkflow && standing(t) == Reviewing && reviewedConflictingHead(row, s.PullRequest) &&
		!owedMergeForward(s, s.PullRequest, Reviewing)
}

// deferredStuck names the pull request, the head and the handoff record the deferred notice is of,
// so a later completion of the round, at another head or with another record, does not inherit the
// wait.
func deferredStuck(pr PullRequest, row Row) DeferredStuck {
	return DeferredStuck{Repo: pr.Repo, Number: pr.Number, Head: pr.Head, Record: row.Record, Version: row.Version}
}

<<<<<<< HEAD
// reviewedHead is row keeping the commit a review step's completion read, as the engine's
// recordStepReview keeps it before the move can raise another agent's entry: the step's next task
// names it as the last reviewed commit. Only a step's run keeps a type, so a run that kept the type
// review is a step's. Only the entry that stands moves it, from a run whose given task no generation
// clear emptied. A role the deployment defines keeps one commit; a role of the issue's plan keeps
// each agent's newest review under the run's claim and entry, and only a commit spelled as a head,
// since the task names it as one.
func reviewedHead(s State, row Row, entry Run, r Report) Row {
	if r.Role != Reviewer {
		if keepsOneCommit(s, r.Role) {
			if r.Commit != "" {
				row.ReviewedHead = r.Commit
			}
			return row
		}
		if !isHead(r.Commit) {
			return row
		}
||||||| merged common ancestors
// reviewedHead is row keeping the commit a review step's completion read, as the engine's
// recordStepReview keeps it before the move can raise another agent's entry: the step's next task
// names it as the last reviewed commit. Only a step's run keeps a type, so a run that kept the type
// review is a step's. Only the entry that stands moves it, from a run whose given task no generation
// clear emptied. A role the deployment defines keeps one commit; a role of the issue's plan keeps
// each agent's newest review under the run's claim and entry, and only a commit spelled as a head,
// since the task names it as one.
func reviewedHead(s State, row Row, entry Run, r Report) Row {
	if entry.Role != r.Role || !entry.ReviewType || !entry.Given || r.Entry != entry.Entry {
		return row
	}
	if keepsOneCommit(s, r.Role) {
		if r.Commit != "" {
			row.ReviewedHead = r.Commit
		}
		return row
	}
	if !isHead(r.Commit) {
		return row
=======
// reviewedHead keeps the given review run's head under its claim and entry, before an ensuing move
// can start another agent. The next task can only name a commit spelled as a head.
func reviewedHead(row Row, entry Run, r Report) Row {
	if entry.Role != r.Role || !entry.ReviewType || !entry.Given || r.Entry != entry.Entry {
		return row
	}
	if !isHead(r.Commit) {
		return row
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	}
	row.Reviews = putReviewRead(row.Reviews, ReviewRead{Claim: entry.Claim, Head: r.Commit, Entry: entry.Entry})
	row.ReviewedHead = r.Commit
	return row
}

// isHead is reviewround.IsHead, the one spelling of a head GitHub reports, which
// TestIsHeadIsReviewroundsSpelling holds the two to.
func isHead(commit string) bool {
	if len(commit) != 40 {
		return false
	}
	for _, c := range []byte(commit) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func putReviewRead(reviews []ReviewRead, read ReviewRead) []ReviewRead {
	return put(reviews, read, func(x, y ReviewRead) int { return cmp.Compare(x.Claim, y.Claim) })
}
