package blockers

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The helpers the blocker-merge tests share: merge reads, seeds of waiting issues, and reads of
// what the judgement plans.

var mergedAt = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

func mergedPull(number int) record.BlockerPullRequest {
	return record.BlockerPullRequest{Repo: "other/repo", Number: number, State: record.PullRequestMerged,
		Base: "trunk", DefaultBranch: "trunk", MergedAt: mergedAt}
}

func readMerge(pulls ...record.BlockerPullRequest) *record.BlockerMerge {
	return &record.BlockerMerge{Issue: "OTHER-9", ReadAt: mergedAt.Add(time.Hour), Known: true, HistoryKnown: true, PullRequests: pulls}
}

// acceptAsAdmissionDoes is the step admission's pass ends with: it judges the line over the
// project's records and accepts each merge a started issue stands past (AcceptMerges).
func acceptAsAdmissionDoes(t *testing.T, tx pgx.Tx, records record.Store, now time.Time) {
	t.Helper()
	ctx := context.Background()
	issues, err := records.LiveIssues(ctx, tx, testProject)
	if err != nil {
		t.Fatal(err)
	}
	slots, err := records.Slots(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, nil)
	if err != nil {
		t.Fatal(err)
	}
	own := record.OwnSlots(issues, slots)
	rows, facts, _, _, err := JudgeLine(ctx, tx, records, testProject, issues, own, facts, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := AcceptMerges(ctx, tx, records, rows, issues, own, facts, nil); err != nil {
		t.Fatal(err)
	}
}

// seedMergeWaiter records key, a root of this project waiting in todo for a slot, and its mirror
// row naming blocker, whose own row shows status in another project.
func seedMergeWaiter(t *testing.T, tx pgx.Tx, records record.Store, key, blocker, status string) {
	t.Helper()
	ctx := context.Background()
	issue := record.Issue{Key: key, Tree: key, Project: testProject, Title: key, Status: "todo", Phase: phase.Admitted, Generation: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}
	if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: testProject, Seq: 1,
		Status: record.Carry("todo"), Blockers: record.Carry([]string{blocker})}); err != nil {
		t.Fatalf("mirror %s: %v", key, err)
	}
	if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: "OTHER", Seq: 1, Status: record.Carry(status)}); err != nil {
		t.Fatalf("mirror %s: %v", blocker, err)
	}
}

// knowTrack records what a read of blocker's Dispatch issue and event log found at seq: the issue in
// status, never reopened from done, and attributed no pull request the record does not hold.
func knowTrack(t *testing.T, tx pgx.Tx, records record.Store, blocker string, seq int64, status string) {
	t.Helper()
	if err := records.PutBlockerTrack(context.Background(), tx, record.BlockerTrack{Issue: blocker, Seq: seq, Status: status,
		HistoryKnown: true, AttributionKnown: true}); err != nil {
		t.Fatal(err)
	}
}

func mergeReadsOf(t *testing.T, tx pgx.Tx, records record.Store, now time.Time) []string {
	t.Helper()
	_, _, merges, _, err := WaitedOn(context.Background(), tx, records, testProject, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, merge := range merges {
		if !merge.TrackOnly {
			keys = append(keys, merge.Issue)
		}
	}
	return keys
}

// seedRecordedMergedBlocker records blocker as an issue the daemon runs, with one pull request
// merged into its default branch at mergedAt, and waiting, a root that waits on it.
func seedRecordedMergedBlocker(t *testing.T, tx pgx.Tx, records record.Store, waiting, blocker string) {
	t.Helper()
	ctx := context.Background()
	seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
	if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying",
		Phase: phase.Merging, Generation: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}); err != nil {
		t.Fatal(err)
	}
	if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: blocker, Repo: "acme/widgets", Number: 7, Branch: "legion/" + blocker,
		Base: "main", State: record.PullRequestMerged, HeadSHA: "head7", MergedAt: mergedAt}); err != nil {
		t.Fatal(err)
	}
}

func unfinishedOf(t *testing.T, tx pgx.Tx, records record.Store, waiting string) []string {
	t.Helper()
	rows, err := Load(context.Background(), tx, records, testProject, []string{waiting})
	if err != nil {
		t.Fatal(err)
	}
	return Unfinished(rows, waiting)
}
