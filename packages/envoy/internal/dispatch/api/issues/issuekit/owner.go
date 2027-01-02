package issuekit

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ProjectOwner(key string) core.Owner {
	return core.Owner{ProjectKey: new(key)}
}

func LockFoundIssueAndRead(ctx context.Context, tx pgx.Tx, key, read string, dest ...any) error {
	if err := core.RefuseMissingIssue(ctx, tx, key); err != nil {
		return err
	}
	return store.LockOwnerAndRead(ctx, tx, store.IssueOwner(key), read, []any{key}, dest...)
}

const IssueKeyQuery = `select key from issues where key = $1`
