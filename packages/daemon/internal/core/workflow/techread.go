package workflow

import (
	"cmp"

	"github.com/sjawhar/envoy/commitid"
)

func technicalReadOwed(s State, t Task, row Row) bool {
	return !s.OutOfWorkflow && standing(t) == Reviewing && reviewedConflictingHead(row, s.PullRequest) &&
		!owedMergeForward(s, s.PullRequest, Reviewing)
}

func deferredStuck(pr PullRequest, row Row) DeferredStuck {
	return DeferredStuck{Repo: pr.Repo, Number: pr.Number, Head: pr.Head, Record: row.Record, Version: row.Version}
}

func reviewedHead(row Row, entry Run, r Report) Row {
	if entry.Role != r.Role || !entry.ReviewType || !entry.Given || r.Entry != entry.Entry {
		return row
	}
	if !commitid.Valid(r.Commit) {
		return row
	}
	row.Reviews = putReviewRead(row.Reviews, ReviewRead{Claim: entry.Claim, Head: r.Commit, Entry: entry.Entry})
	row.ReviewedHead = r.Commit
	return row
}

func putReviewRead(reviews []ReviewRead, read ReviewRead) []ReviewRead {
	return put(reviews, read, func(x, y ReviewRead) int { return cmp.Compare(x.Claim, y.Claim) })
}
