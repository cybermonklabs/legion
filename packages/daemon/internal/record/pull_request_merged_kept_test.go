package record_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A pull request that merged stays merged, and merged where it merged, whatever a later write of
// its row says: GitHub merges a pull request once, so a write of it open, or merged elsewhere, is
// a write from a read made before the merge. #7 merges into another issue's branch, and a handler
// that read it before the merge then writes it open at a later head: the row keeps it merged into
// that branch, and takes the later head.
//
// The fault it catches is a write that moves the row out of merged (its control: the upsert that
// takes the written state whole).
func TestALaterWriteKeepsAMergedPullRequestMergedWhereItMerged(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress"}
	merged := record.PullRequest{Issue: issue.Key, Repo: "acme/widgets", Number: 7, Branch: "legion/LEGION-208", HeadSHA: "h1",
		Failing: []string{}, State: record.PullRequestMerged, MergeSHA: "m1", MergedAt: time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC),
		MergedIntoIssueBase: true}
	stale := merged
	stale.HeadSHA, stale.State, stale.MergedIntoIssueBase = "h2", record.PullRequestOpen, false
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, phase.Merging)
		must(t, records.PutPullRequest(t.Context(), tx, merged))
		must(t, records.PutPullRequest(t.Context(), tx, stale))
		got, err := records.PullRequestByNumber(t.Context(), tx, "acme/widgets", 7)
		must(t, err)
		if got == nil || got.State != record.PullRequestMerged || !got.MergedIntoIssueBase {
			t.Fatalf("#7 after a later write of it open reads %+v, want it merged into another issue's base", got)
		}
		if got.HeadSHA != "h2" {
			t.Fatalf("#7's head after the later write = %q, want the written h2: only the merge is kept", got.HeadSHA)
		}
	})
}
