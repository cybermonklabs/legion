package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A close read queued before a production next change counts for that change when its read begins
// after the change started. The executor carries the record's generation to the workflow, so passing
// after_merge checks end the change without a pull request.
func TestACloseReadQueuedBeforeAProductionChangeCountsForIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	since := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	readAt := since.Add(time.Hour)
	issue := waitingIssue(t, since, record.StoredWait{Entered: since})
	issue.Phase, issue.Status = phase.Implementing, "in_progress"
	issue.Generation, issue.NextChange, issue.NextChanges = 4, 4, 1
	putOutboxIssue(t, pool, records, issue)
	merge := record.Merge{Number: 70, Head: "1111111111111111111111111111111111111111",
		SHA: "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0", Base: "main", Repo: "acme/widgets", MergedAt: since}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := records.PutMergeSnapshot(ctx, tx, issue.Key, merge); err != nil {
			return err
		}
		_, err := records.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: 3,
			Kind: record.DefectKindProduction, Text: "The service failed after its merge.", ReportedAt: since, CarriedBy: 4})
		return err
	}); err != nil {
		t.Fatalf("store the merge and the production defect: %v", err)
	}
	const artifactID = "verification-208"
	blocks := []dispatch.DocumentBlock{{ID: "c-after", Type: "check", Attributes: map[string]string{"when": "after_merge"},
		Text: "The service answers after the merge."}}
	board := &closeReadBoard{
		outboxDispatch: &outboxDispatch{
			issue:    dispatch.Issue{Key: issue.Key, Status: issue.Status},
			approval: dispatch.Approval{IssueKey: issue.Key, State: "approved", LatestVersion: 1},
		},
		results: dispatch.IssueResults{Issue: issue.Key, VerificationArtifactID: artifactID, Checks: []dispatch.CheckBlock{{
			BlockID: "c-after", ArtifactID: artifactID, When: dispatch.CheckAfterMerge,
			ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: merge.SHA}},
			PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsYes},
		}}},
		approved: 1,
		blocks:   map[int][]dispatch.DocumentBlock{1: blocks},
	}
	runner := &outbox{log: quietLogger(), pool: pool, records: records, dispatch: board,
		handlers: []intake.Handler{engine}, now: func() time.Time { return readAt }}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, issue.Key, record.CloseRead{Generation: 3}, since))
	err := runner.execute(ctx, row)
	runner.settle(ctx, row, err)
	if err != nil {
		t.Fatalf("run the close read queued before the change: %v", err)
	}

	got := storedIssueOf(t, ctx, pool, records, issue.Key)
	if got.NextChange != 0 || got.Phase != phase.Verifying {
		t.Fatalf("%s after the read has next change %d and phase %s, want no open next change and phase %s",
			issue.Key, got.NextChange, got.Phase, phase.Verifying)
	}
	var wait record.StoredWait
	if err := json.Unmarshal(got.CloseWait, &wait); err != nil {
		t.Fatalf("decode the stored wait of %s: %v", issue.Key, err)
	}
	if wait.Ended == nil || wait.Ended.Generation != 4 || wait.Ended.PullRequest != 0 {
		t.Fatalf("%s's stored change end = %+v, want generation 4 ended with pull request 0", issue.Key, wait.Ended)
	}

	var read *record.CheckRead
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		read, err = records.NewestCheckRead(ctx, tx, issue.Key)
		return err
	}); err != nil {
		t.Fatalf("read the stored checks of %s: %v", issue.Key, err)
	}
	if read == nil || read.Generation != 4 {
		t.Fatalf("%s's stored check read = %+v, want a read of generation 4 rather than queued generation 3", issue.Key, read)
	}
}
