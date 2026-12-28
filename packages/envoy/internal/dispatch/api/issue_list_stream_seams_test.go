package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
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
