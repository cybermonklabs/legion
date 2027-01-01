package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const issueKeyQuery = `select key from issues where key = $1`

func lockFoundIssueAndRead(ctx context.Context, tx pgx.Tx, key, read string, dest ...any) error {
	if err := core.RefuseMissingIssue(ctx, tx, key); err != nil {
		return err
	}
	return store.LockOwnerAndRead(ctx, tx, store.IssueOwner(key), read, []any{key}, dest...)
}
