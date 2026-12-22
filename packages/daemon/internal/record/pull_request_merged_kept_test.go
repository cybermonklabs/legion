package record_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A write of a merged pull request that does not say merged writes nothing: GitHub merges a pull
// request once, so every column of such a write was read before the merge. #7 merges at head h2,
// as its task's own or into another issue's branch, and then a write of the read made before the
// merge arrives: open, at the older head h1, with no merge commit, no merge time and not merged as
// its own. The row after it is the row before it.
//
// The fault it catches is a stale write that undoes any part of the merge (its control: the upsert
// that takes the written columns, which reads #7 open, or merged with no merge commit, no time and
// not as its task's own).
func TestAWriteReadBeforeTheMergeLeavesAMergedPullRequestAsItWas(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name               string
		intoIssueBase, own bool
	}{
		{name: "merged as its task's own", own: true},
		{name: "merged into another issue's branch", intoIssueBase: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress"}
			merged := record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 7, Branch: "legion/LEGION-208", HeadSHA: "h2",
				Failing: []string{}, State: record.PullRequestMerged, MergeSHA: "m2", MergedAt: time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC),
				MergedIntoIssueBase: c.intoIssueBase, MergedAsOwn: c.own}
			stale := record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 7, Branch: "legion/LEGION-208", HeadSHA: "h1",
				Failing: []string{}, State: record.PullRequestOpen}
			inTx(t, st, func(tx pgx.Tx) {
				seedAt(t, tx, issue, phase.Merging)
				must(t, records.PutPullRequest(t.Context(), tx, merged, record.PullRequestWritePut))
				before, err := records.PullRequestByNumber(t.Context(), tx, "acme/widgets", 7)
				must(t, err)
				must(t, records.PutPullRequest(t.Context(), tx, stale, record.PullRequestWritePut))
				got, err := records.PullRequestByNumber(t.Context(), tx, "acme/widgets", 7)
				must(t, err)
				if before == nil || got == nil || got.State != before.State || got.MergedIntoIssueBase != before.MergedIntoIssueBase ||
					got.MergedAsOwn != before.MergedAsOwn || got.MergeSHA != before.MergeSHA || !got.MergedAt.Equal(before.MergedAt) ||
					got.HeadSHA != before.HeadSHA {
					t.Fatalf("#7 after a write read before its merge reads %+v; want it as it was, %+v", got, before)
				}
			})
		})
	}
}
