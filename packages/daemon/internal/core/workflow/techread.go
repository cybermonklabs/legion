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

// reviewedHead keeps the given review run's head under its claim and entry, before an ensuing move
// can start another agent. The next task can only name a commit spelled as a head.
func reviewedHead(row Row, entry Run, r Report) Row {
	if entry.Role != r.Role || !entry.ReviewType || !entry.Given || r.Entry != entry.Entry {
		return row
	}
	if !isHead(r.Commit) {
		return row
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
