package record_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
				must(t, records.PutPullRequest(t.Context(), tx, merged))
				before, err := records.PullRequestByNumber(t.Context(), tx, "acme/widgets", 7)
				must(t, err)
				must(t, records.PutPullRequest(t.Context(), tx, stale))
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
