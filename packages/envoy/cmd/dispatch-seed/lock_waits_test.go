package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The release before's term statistics build waits for a project's totals row past the role's
// default statement_timeout and gives its transaction back the bound in force before
// (store.ExecLockWait): a refresh of the same project ahead holds the row through its whole
// transaction (storetest.RequireLockWaitsPastTheRolesDefault). The row is the one that release's
// claim makes for a project the test writes first.
func TestTheTermStatisticsRowLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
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

// The seed's copy of the Legion observations waits for the observations' advisory lock past the
// role's default statement_timeout and gives its transaction back the bound in force before
// (store.ExecLockWait): a write of the observations ahead holds the lock through its whole
// transaction (storetest.RequireLockWaitsPastTheRolesDefault).
func TestTheLegionObservationsLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the Legion observations' lock (lockLegionObservations)", Hold: lockLegionObservations, Wait: lockLegionObservations},
	})
}
