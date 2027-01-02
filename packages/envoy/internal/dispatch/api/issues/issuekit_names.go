package issues

import (
	"context"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

// These names go when their last user names them in issues/issuekit.
const (
	CheckResultsReadBound = issuekit.CheckResultsReadBound
	assigneeQuery         = issuekit.AssigneeQuery
	issueKeyQuery         = issuekit.IssueKeyQuery
)

func TextsForViewer[T any](ctx context.Context, everyRow T, limited T) (T, []any) {
	return issuekit.TextsForViewer[T](ctx, everyRow, limited)
}

func lockFoundIssueAndRead(ctx context.Context, tx pgx.Tx, key string, read string, dest ...any) error {
	return issuekit.LockFoundIssueAndRead(ctx, tx, key, read, dest...)
}
