package issues

import (
	"context"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

// These names go when their last user names them in issues/issuekit.
type (
	issueRoleHolder = issuekit.IssueRoleHolder
)

const (
	CheckResultsReadBound = issuekit.CheckResultsReadBound
)

func lockFoundIssueAndRead(ctx context.Context, tx pgx.Tx, key string, read string, dest ...any) error {
	return issuekit.LockFoundIssueAndRead(ctx, tx, key, read, dest...)
}
