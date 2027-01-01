package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// The release before's term statistics build waits for a project's totals row past the role's
// default statement_timeout and gives its transaction back the bound in force before
// (store.ExecLockWait): a refresh of the same project ahead holds the row through its whole
// transaction (storetest.RequireLockWaitsPastTheRolesDefault). The row is the one that release's
// claim makes for a project the test writes first.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheTermStatisticsRowLockWaitsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('WAIT', 'Wait', 'alice')`); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, searchTermTotalsClaimBeforeSnapshots, "WAIT"); err != nil {
		t.Fatalf("claim the project's totals row: %v", err)
	}
	totals := func(ctx context.Context, tx pgx.Tx) error {
		return lockSearchTermTotalsBeforeSnapshots(ctx, tx, "WAIT")
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a project's term totals (lockSearchTermTotalsBeforeSnapshots)", Hold: totals, Wait: totals},
	})
}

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
