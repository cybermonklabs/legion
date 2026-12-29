package core

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type ServerIssueListState struct {
	IssueStreamBlockSize        int
	IssueStreamBlockCap         int
	IssueStreamRun              int
	IssueStreamStatementTimeout time.Duration
	IssueStreamBeforeFetch      func(ctx context.Context, fetch int, tx pgx.Tx) error
	RouteStatusBeforeSummaries  func()
}
