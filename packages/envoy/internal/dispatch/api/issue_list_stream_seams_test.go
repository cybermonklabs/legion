package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

func setIssueStreamBlockSize(served *server, blockSize int) bool {
	served.issueStreamBlockSize, served.issueStreamBlockCap = blockSize, blockSize
	return true
}

func setIssueStreamBlocks(served *server, first, largest int) bool {
	served.issueStreamBlockSize, served.issueStreamBlockCap = first, largest
	return true
}

func setIssueStreamExplainSettings(settings *[]string) bool {
	*settings = append(*settings, "set local work_mem = '"+issueStreamWorkMem+"'")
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

func setIssueStreamBuffered(served *server, buffered bool) bool {
	served.issueStreamBuffered = buffered
	return true
}

func setIssueStreamBeforeFetch(served *server, hook func(ctx context.Context, fetch int, tx pgx.Tx) error) bool {
	served.issueStreamBeforeFetch = hook
	return true
}
