//go:build testhooks

package apitest

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func IssueOwnerIsFree(ctx context.Context, database *store.Store, issue string) (free bool, err error) {
	err = pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		taken, err := store.TryLockOwners(ctx, tx, store.IssueOwner(issue))
		free = len(taken) == 1
		return err
	})
	return free, err
}
