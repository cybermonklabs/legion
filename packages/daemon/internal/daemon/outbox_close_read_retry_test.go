package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A failed close read keeps its own outbox row on the retry backoff, writes no version of
// close-wait.md, and adds no second read. Its successful retry restores the full stored wait,
// including the check's since, without publishing a version.
func TestAFailedCloseReadRetriesItsRowWithoutPublishingTheWait(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	entered := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	const issueKey = "LEGION-208"
	const merge = "4444444444444444444444444444444444444444"
	putOutboxIssue(t, pool, records, waitingIssue(t, entered, record.StoredWait{Entered: entered}))
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.PutMergeSnapshot(ctx, tx, issueKey, record.Merge{Number: 42,
			Head: "1111111111111111111111111111111111111111", SHA: merge, Base: "main", Repo: "acme/widgets", MergedAt: entered})
		return err
	}); err != nil {
		t.Fatalf("store the merge snapshot: %v", err)
	}
	board := &closeReadBoard{outboxDispatch: &outboxDispatch{issue: dispatch.Issue{Key: issueKey, Status: "testing"}},
		results: dispatch.IssueResults{Issue: issueKey, Checks: []dispatch.CheckBlock{{BlockID: "c-after", When: dispatch.CheckAfterMerge,
			ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: merge}},
			PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}}}}}
	now := entered.Add(time.Minute)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Clock: func() time.Time { return now }}, quietLogger())
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: board,
		handlers: []intake.Handler{engine}, now: func() time.Time { return now }, log: quietLogger()}
	queueRead := func() int64 {
		t.Helper()
		enqueueOutbox(t, pool, records, mustOutboxRow(t, issueKey, record.CloseRead{Generation: 3}, now))
		var id int64
		if err := pool.QueryRow(ctx, "select id from outbox where issue = $1 and kind = 'close_read'", issueKey).Scan(&id); err != nil {
			t.Fatalf("read the queued close read's id: %v", err)
		}
		return id
	}
	rowsOf := func(kind string) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, "select count(*) from outbox where issue = $1 and kind = $2", issueKey, kind).Scan(&count); err != nil {
			t.Fatalf("count %s's %s rows: %v", issueKey, kind, err)
		}
		return count
	}
	storedJSON := func() json.RawMessage {
		t.Helper()
		issue, err := runner.recordedIssue(ctx, issueKey)
		if err != nil || issue == nil {
			t.Fatalf("read the waiting issue = %+v, %v", issue, err)
		}
		return issue.CloseWait
	}

	queueRead()
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the counted close read: %v", err)
	}
	before := storedJSON()
	var counted record.StoredWait
	if err := json.Unmarshal(before, &counted); err != nil {
		t.Fatal(err)
	}
	if len(counted.Checks) != 1 || counted.Checks[0].ID != "c-after" || counted.Unread != nil || rowsOf("close_read") != 0 {
		t.Fatalf("the first read's wait = %s, want the counted check and its outbox row finished", before)
	}
	if _, err := pool.Exec(ctx, "delete from outbox where issue = $1 and kind = 'close_wait_publish'", issueKey); err != nil {
		t.Fatalf("finish the counted read's publish row: %v", err)
	}

	now = now.Add(time.Minute)
	id := queueRead()
	board.resultsErr = errors.New("call Dispatch GET /api/v1/issues/LEGION-208/results: context deadline exceeded")
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the failed close read: %v", err)
	}
	var keptID int64
	var attempts int
	var nextAt time.Time
	if err := pool.QueryRow(ctx, "select id, attempts, next_at from outbox where issue = $1 and kind = 'close_read'", issueKey).
		Scan(&keptID, &attempts, &nextAt); err != nil {
		t.Fatalf("read the failed row's retry: %v", err)
	}
	if want := now.Add(record.RetryBackoff(0)); keptID != id || attempts != 1 || !nextAt.Equal(want) {
		t.Fatalf("the failed row = id %d, attempts %d, next_at %s; want id %d, attempts 1, next_at %s", keptID, attempts, nextAt, id, want)
	}
	if reads, publishes := rowsOf("close_read"), rowsOf("close_wait_publish"); reads != 1 || publishes != 0 {
		t.Fatalf("rows after the failure = %d close_read, %d close_wait_publish; want the one retry and no publish", reads, publishes)
	}

	board.resultsErr = nil
	now = nextAt
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the successful retry: %v", err)
	}
	var retried bool
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		retried, err = records.Processed(ctx, tx, "outbox", fmt.Sprintf("close-read:%s:%d:2", issueKey, id))
		return err
	}); err != nil {
		t.Fatalf("read whether the same row's retry was applied: %v", err)
	}
	if !retried {
		t.Fatal("the same close_read row's second attempt was not applied")
	}
	if reads, publishes := rowsOf("close_read"), rowsOf("close_wait_publish"); reads != 0 || publishes != 0 {
		t.Fatalf("rows after recovery = %d close_read, %d close_wait_publish; want none", reads, publishes)
	}
	if after := storedJSON(); !bytes.Equal(after, before) {
		t.Fatalf("the recovered wait = %s, want the full wait before the failure %s", after, before)
	}
}
