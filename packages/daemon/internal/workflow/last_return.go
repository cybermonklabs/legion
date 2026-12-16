package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// clearLastReturnOnHeadMove clears the last head_failed return of the task whose pull request a write
// moves away from the head that return was made at (record.LastReturn, design row 1 of INFRA-3570):
// the workflow core makes no second return at a head it returned at, and a new head is a new head.
// recorded is the row as the record held it before the write and next the row written. A pull
// request of no task, a write that keeps the head, and a task whose last return was made at another
// head leave the record as it is.
func (e *Engine) clearLastReturnOnHeadMove(ctx context.Context, tx pgx.Tx, recorded *record.PullRequest, next record.PullRequest) error {
	if recorded == nil || recorded.Task == "" || recorded.HeadSHA == "" || recorded.HeadSHA == next.HeadSHA {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, recorded.Issue)
	if err != nil || issue == nil {
		return err
	}
	returns, err := record.LastReturnsOf(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	if last, ok := returns[recorded.Task]; !ok || last.Head != recorded.HeadSHA {
		return nil
	}
	return record.SetLastReturn(ctx, tx, issue.Key, issue.Generation, recorded.Task, record.LastReturn{})
}
