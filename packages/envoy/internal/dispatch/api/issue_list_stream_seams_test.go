package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func setIssueStreamBlockSize(served *server, blockSize int) bool {
	return setIssueStreamBlocks(served, blockSize, blockSize) && setIssueStreamRun(served, blockSize)
}

func setIssueStreamBlocks(served *server, first, largest int) bool {
	served.issueStreamBlockSize, served.issueStreamBlockCap = first, largest
	return true
}

func setIssueStreamRun(served *server, keys int) bool {
	served.issueStreamRun = keys
	return true
}

func setIssueStreamBound(served *server, bound time.Duration) bool {
	served.deps.IssueStreamBound = bound
	return true
}

func setIssueStreamStatementTimeout(served *server, timeout time.Duration) bool {
	served.issueStreamStatementTimeout = timeout
	return true
}

func setIssueStreamBeforeFetch(served *server, hook func(ctx context.Context, fetch int, tx pgx.Tx) error) bool {
	served.issueStreamBeforeFetch = hook
	return true
}

func readIssuesByKey(ctx context.Context, tx pgx.Tx, keys []string, moved bool) ([]displaymodel.IssueSummary, error) {
	issues := []displaymodel.IssueSummary{}
	if len(keys) == 0 {
		return issues, nil
	}
	batch := &pgx.Batch{}
	queueIssuesByKey(batch, keys, moved, &issues)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return issues, nil
}

func hideIssueKeys(t *testing.T, ctx context.Context, served *server, issues []displaymodel.IssueSummary) {
	t.Helper()
	if !viewerHidesRows(ctx) {
		return
	}
	ctx, read, err := served.deps.Store.Pool.TakeBatchedRead(ctx)
	if err != nil {
		t.Fatalf("take the connection that hides the keys of a list's rows: %v", err)
	}
	defer read.Release(ctx)
	if err := read.Begin(ctx, func(*pgx.Batch) {}); err != nil {
		t.Fatalf("begin the read that hides the keys of a list's rows: %v", err)
	}
	if err := (issueKeySight{}).hide(ctx, read, issues, true); err != nil {
		t.Fatalf("hide the keys of a list's rows: %v", err)
	}
}
