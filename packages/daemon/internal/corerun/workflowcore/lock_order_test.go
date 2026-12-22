package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// The one order of locks the workflow core's applies keep: the pool's fact gate, the project
// barrier, the tree and pull-request keys, the issue's core_issue_tables row, the subject's
// core_subjects row, and last the project's core_obligation_tables row where the step needs it.
// So an apply that waits on the barrier holds no row of the core and no pull-request key. It is
// held where the apply's own transaction takes the barrier (a direct apply, store.TransactScoped)
// and where the core's lock of the composition takes it (an apply in a transaction the runner
// marked and that holds no barrier yet, testpg.TransactNoBarrierYet). Neither case runs in a waived
// transaction (testpg.TransactUnserialized), in which no take sends anything.
func TestAComposedApplyWaitingOnTheBarrierHoldsNoRowOfTheCore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		apply func(ctx context.Context, r *rig, key string, e workflow.Event) error
	}{
		{"a direct apply", func(ctx context.Context, r *rig, key string, e workflow.Event) error {
			_, err := r.runner().Apply(ctx, issueKey, key, workflowcore.Event(issueKey, e))
			return err
		}},
		{"an apply whose lock of the composition takes the barrier", func(ctx context.Context, r *rig, key string, e workflow.Event) error {
			return testpg.TransactNoBarrierYet(ctx, r.facts, func(ctx context.Context, tx pgx.Tx) error {
				_, err := r.runner().ApplyIn(ctx, tx, issueKey, key, workflowcore.Event(issueKey, e))
				return err
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, report := planned(t)
			ctx := t.Context()
			holder, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := treelock.HoldExclusiveForTests(ctx, holder, testpg.Project); err != nil {
				t.Fatal(err)
			}
			var holderPID int32
			if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatal(err)
			}
			applied := make(chan error, 1)
			go func() { applied <- tc.apply(ctx, r, report.Key, workflow.NewReport(0, report)) }()
			var waiter int32
			if !testwait.Holds(testpg.BarrierWaitBound, testwait.Poll, func() bool {
				// Advisory locks are per database, and the package's other tests wait on barriers of
				// databases of their own: only a waiter in this test's database is the apply.
				err := r.pool.QueryRow(ctx, `select coalesce(min(pid), 0) from pg_locks
					where locktype = 'advisory' and not granted and classid = 1208004 and objsubid = 2 and pid <> $1
					and database = (select oid from pg_database where datname = current_database())`, holderPID).Scan(&waiter)
				return err == nil && waiter != 0
			}) {
				_ = holder.Rollback(context.Background())
				t.Fatalf("the apply did not wait on the project barrier the test holds (it answered %v)", <-applied)
			}
			var held []string
			if err := r.pool.QueryRow(ctx, `select coalesce(array_agg(case when l.locktype = 'relation' then c.relname || ' ' || l.mode
					else 'pull-request key ' || l.objid end order by 1), '{}')
				from pg_locks l left join pg_class c on c.oid = l.relation
				where l.pid = $1 and l.granted and (
					(l.locktype = 'relation' and c.relname in ('core_issue_tables', 'core_obligation_tables', 'core_subjects') and l.mode in ('RowShareLock', 'RowExclusiveLock'))
					or (l.locktype = 'advisory' and l.classid = 1208005))`, waiter).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if len(held) > 0 {
				t.Errorf("while it waited on the project barrier the apply held %v, want none: the barrier comes before the pull-request keys and the core's rows", held)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-applied; err != nil {
				t.Fatalf("the apply once the barrier was let go: %v", err)
			}
		})
	}
}
