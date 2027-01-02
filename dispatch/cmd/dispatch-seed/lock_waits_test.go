package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheAskOpeningsRewriteWaitsPastTheRolesDefault(t *testing.T) {
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{
			Name: "the ask opening's rewrite",
			Hold: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, lockFillTableQuery)
				return err
			},
			Wait: func(ctx context.Context, tx pgx.Tx) error {
				return rewriteAskOpenedVersion(ctx, tx, "no-such-ask")
			},
		},
	})
}
