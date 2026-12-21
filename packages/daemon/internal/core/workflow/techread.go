package workflow

import "cmp"

// technicalReadOwed is the engine's technicalReviewReadOwed: a reviewer's completion with no
// decision at the confirmed conflicting head of its task's open pull request may be a technical
// review whose required checks cannot run on that head, which only GitHub's merge state for the head
// tells apart from an undecided round, so the round's stuck notice waits for that read. A merge
// forward owed for the head already answers the conflict, and an issue out of the workflow asks for
// no read. The engine's test that the daemon reads merge states at all is left out: every daemon
// reads them, and only a test engine does not.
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
	}
	row.Reviews = putReviewRead(row.Reviews, ReviewRead{Claim: entry.Claim, Head: r.Commit, Entry: entry.Entry})
	row.ReviewedHead = r.Commit
	return row
}

// reportReviewed is row keeping the commit a reviewer's report read where the report alone decides
// its review step (githubDecides false: the task's own work, or every input it attests, is on main),
// as the engine's recordReview keeps the builtin reviewer's (workflow/review_round.go,
// record.RecordReview): the report's commit becomes row's ReviewedHead and is filed in row's Reviews
// under the claim and entry of the run the report is of. Where GitHub decides, the reviewer's own
// review on GitHub records it in the engine, and the report records nothing. Only the entry that
// stands moves it, from a given run of the report's role, and a report that names no commit moves
// nothing; a run with no claim keeps the commit alone, as the engine keeps it for an issue whose key
// names no claim.
func reportReviewed(row Row, entry Run, r Report) Row {
	if r.Commit == "" || entry.Role != r.Role || !entry.Given || r.Entry != entry.Entry {
		return row
	}
	if entry.Claim != "" {
		row.Reviews = putReviewRead(row.Reviews, ReviewRead{Claim: entry.Claim, Head: r.Commit, Entry: entry.Entry})
	}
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
