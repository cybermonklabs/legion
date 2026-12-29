package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func setIssueStreamBlockSize(served *server, blockSize int) {
	setIssueStreamBlocks(served, blockSize, blockSize)
	setIssueStreamRun(served, blockSize)
}

func setIssueStreamBlocks(served *server, first, largest int) {
	served.issueStreamBlockSize, served.issueStreamBlockCap = first, largest
}

func setIssueStreamRun(served *server, keys int) {
	served.issueStreamRun = keys
}

func setIssueStreamBound(served *server, bound time.Duration) {
	served.deps.IssueStreamBound = bound
}

func setIssueStreamStatementTimeout(served *server, timeout time.Duration) {
	served.issueStreamStatementTimeout = timeout
}

func setIssueStreamBeforeFetch(served *server, hook func(ctx context.Context, fetch int, tx pgx.Tx) error) {
	served.issueStreamBeforeFetch = hook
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
