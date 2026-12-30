package core

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type ServerIssueListState struct {
	IssueStreamBlockSize        int                                                   `json:"-" dispatch:"private"`
	IssueStreamBlockCap         int                                                   `json:"-" dispatch:"private"`
	IssueStreamRun              int                                                   `json:"-" dispatch:"private"`
	IssueStreamStatementTimeout time.Duration                                         `json:"-" dispatch:"private"`
	IssueStreamBeforeFetch      func(ctx context.Context, fetch int, tx pgx.Tx) error `json:"-" dispatch:"private"`
	RouteStatusBeforeSummaries  func()                                                `json:"-" dispatch:"private"`
}
