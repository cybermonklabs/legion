package embedqueue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/upkeep"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// The kept fold's transaction sets a bound of its own as it begins (countsTransaction) and takes the
// counts lock through the registry, whose wait keeps a bound its transaction set, so the lock waits
// under that bound: never under the role's default statement_timeout, and never with that default
// lifted. Another process's fold holds the lock through its whole transaction.
//
//nolint:paralleltest // each case gives the role a default statement_timeout in the test's database.
func TestTheCoverageCountsLockWaitsUnderItsTransactionsOwnBound(t *testing.T) {
	database := storetest.Open(t)
	for _, tc := range []struct {
		name               string
		roleDefault, bound time.Duration
		endsAtItsBound     bool
	}{
		{name: "a bound past the role's default outlasts it", roleDefault: storetest.LockWaitRoleDefault, bound: 5 * time.Second},
		{name: "a bound short of the role's default ends the wait", roleDefault: 3 * time.Second, bound: 400 * time.Millisecond, endsAtItsBound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			storetest.SetRoleDefault(t, database, tc.roleDefault)
			counts := storetest.SingleConnection(t, database)
			holding := storetest.Reopened(t, database, func(*pgxpool.Config) {})
			holder, err := holding.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the counts lock: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if _, err := advisorystore.LockSearchCoverageCounts().Exec(ctx, holder); err != nil {
				t.Fatalf("hold the counts lock: %v", err)
			}
			var pid uint32
			if err := counts.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the counts transaction's backend: %v", err)
			}

			started := time.Now()
			answered := make(chan error, 1)
			go func() {
				answered <- countsTransaction(ctx, clock.Real(), started.Add(tc.bound), counts, func(tx pgx.Tx) error { return lockCounts(ctx, tx) })
			}()
			if err, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("the counts transaction answered %v before it queued behind the held counts lock", err)
			}
			if !tc.endsAtItsBound {
				storetest.HoldPastTheDefault(t)
				if err := holder.Commit(ctx); err != nil {
					t.Fatalf("let the counts lock go: %v", err)
				}
				if err := testwait.Receive(t, "the counts transaction to commit once the lock was let go", answered); err != nil {
					t.Fatalf("the counts transaction answered %v after waiting %s past the role's default of %s under its own bound of %s, want nil",
						err, storetest.LockWaitPastTheDefault, tc.roleDefault, tc.bound)
				}
				return
			}
			select {
			case err = <-answered:
			case <-time.After(2 * tc.roleDefault):
				t.Fatalf("the counts transaction still waits behind the held lock after %s, want SQLSTATE 57014 at its own bound of %s", time.Since(started), tc.bound)
			}
			waited := time.Since(started)
			if !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
				t.Fatalf("the counts transaction answered %v after %s behind the held lock, want SQLSTATE 57014 at its own bound of %s", err, waited, tc.bound)
			}
			if waited < tc.bound-time.Millisecond || waited >= tc.roleDefault {
				t.Fatalf("the counts transaction's wait ended after %s, want at its own bound of %s (less the 1 ms store.StatementTimeout truncates), before the role's default of %s", waited, tc.bound, tc.roleDefault)
			}
		})
	}
}

// The queue's store, retry and repair wait for the tables and the rows they lock past the role's
// default statement_timeout and give their transaction back the bound in force before
// (store.ExecLockWait, store.QueueLockWait): a writer ahead holds a table, or another store holds
// an item's vector or queue row, through its whole transaction. The upkeep recount's lock of its
// input tables waits the same way, under the counts transaction's own bound in production.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheQueuesLockWaitsPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'LOCK-1', 'Held.', 'h1')`)
	mustExec(t, database.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash) values ('comment', 'LOCK-1', 'Held.', 'h1')`)
	exclusive := func(table string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `lock table `+table+` in access exclusive mode`)
			return err
		}
	}
	kinds, ids, hashes := []string{"comment"}, []string{"LOCK-1"}, []string{"h1"}
	tables := func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockItems(ctx, tx, nil); !errors.Is(err, errNoRowFree) {
			return err
		}
		return nil
	}
	vectors := func(ctx context.Context, tx pgx.Tx) error { return lockVectorRows(ctx, tx, kinds, ids) }
	queued := func(ctx context.Context, tx pgx.Tx) error { return lockQueuedRows(ctx, tx, kinds, ids, hashes) }
	items := func(ctx context.Context, tx pgx.Tx) error { return lockQueueItemRows(ctx, tx, kinds, ids) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the queue's input tables (lockItems)", Hold: exclusive("issues"), Wait: tables},
		{Name: "the queue's own tables (lockItems)", Hold: exclusive("embedding_queue"), Wait: tables},
		{Name: "an item's vector row (lockVectorRows)", Hold: vectors, Wait: vectors},
		{Name: "an item's queue row (lockQueuedRows)", Hold: queued, Wait: queued},
		{Name: "an item's queue row for a repair (lockQueueItemRows)", Hold: items, Wait: items},
		{Name: "the upkeep recount's input tables (lockRecountInputs)", Hold: exclusive("handoffs"), Wait: lockRecountInputs},
	})
}

//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheKeptFoldsSwitchFenceWaitsPastTheRolesDefault(t *testing.T) {
	fence := func(ctx context.Context, tx pgx.Tx) error {
		_, err := upkeep.HoldKeptTriggers(ctx, tx)
		return err
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "the kept fold's switch fence", Hold: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `lock table public.search_upkeep_switched in exclusive mode`)
			return err
		}, Wait: fence},
	})
}
