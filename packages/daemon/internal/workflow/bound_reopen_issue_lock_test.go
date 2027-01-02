package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestABoundReopenOfAnUnrecordedIssueWaitsForItsIssueLock: a labelled, bound member with no record rejoins its
// parent's live tree (plan J-b). A native launch of that issue finds no row either, so both take
// store.LockNativeTaskIssue and read the issue again. PlanBoundReopen takes the lock before that read, so it waits for a
// holder and then sees what the holder committed. The holder here writes the issue's row under the lock; the join then
// waits instead of placing the issue.
func TestABoundReopenOfAnUnrecordedIssueWaitsForItsIssueLock(t *testing.T) {
	t.Parallel()
	const member, root = "LEGION-210", "LEGION-208"
	fact := intake.DispatchIssue{Key: member, Seq: 4, Type: "issue.updated", Status: "in_progress", Title: "member", Parent: root, Rank: "V",
		ResolvedRepo: "sjawhar/legion", HandedOver: true, TaskBoundKnown: true, TaskBound: true, AncestorReopenSeq: 4}
	type planned struct {
		join *BoundReopen
		err  error
	}
	// plan runs PlanBoundReopen in its own fact transaction under a held tree lock, as admission does, and sends the
	// transaction's backend before it plans. It rolls back: the test reads the decision, not a write.
	plan := func(t *testing.T, pool *pgxpool.Pool) (backend int32, ended chan planned) {
		t.Helper()
		pids, ended := make(chan int32, 1), make(chan planned, 1)
		ctx := testpg.Held(t, pg.InClass(t.Context(), pg.ClassFacts))
		go func() {
			var out planned
			defer func() { ended <- out }()
			tx, err := testpg.ForProject(pool).BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				out.err = err
				close(pids)
				return
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			var pid int32
			if out.err = tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); out.err != nil {
				close(pids)
				return
			}
			pids <- pid
			out.join, out.err = testEngine(config.DesignGateRootIssues, nil).PlanBoundReopen(ctx, tx, nil, fact)
		}()
		backend, began := <-pids
		if !began {
			t.Fatalf("begin the join's transaction: %v", testwait.Receive(t, "the join's transaction to end", ended).err)
		}
		return backend, ended
	}
	// holder takes the issue's lock, as a native launch that found no row does, and, when row is set, writes the
	// issue's row under it. It holds its transaction open until release, then commits.
	holder := func(t *testing.T, pool *pgxpool.Pool, row bool) (backend int32, release func() error) {
		t.Helper()
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
		if err := tx.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&backend); err != nil {
			t.Fatal(err)
		}
		if err := store.LockNativeTaskIssue(t.Context(), tx, member); err != nil {
			t.Fatalf("take the issue lock of %s: %v", member, err)
		}
		if row {
			parent := root
			if err := recordtest.WriteIssue(t.Context(), tx, record.NewStore(), record.Issue{Key: member, Repo: "sjawhar/legion", DefaultBranch: "main",
				GitHubRepo: "sjawhar/legion", Tree: root, Parent: &parent, Project: "LEGION", Title: "member", Phase: phase.Planning, Generation: 1,
				Status: "in_progress", Rank: "V", HandedOver: true}); err != nil {
				t.Fatalf("write the row of %s under its issue lock: %v", member, err)
			}
		}
		return backend, func() error { return tx.Commit(t.Context()) }
	}
	// waits fails the test when the join ends before it is seen waiting on the holder's backend.
	waits := func(t *testing.T, pool *pgxpool.Pool, waiter, holding int32, ended chan planned) {
		t.Helper()
		testwait.Eventually(t, "the join to wait for the issue lock", func() bool {
			select {
			case out := <-ended:
				t.Fatalf("the join ended (%+v, %v) before it was seen waiting on backend %d, which holds the issue lock of %s", out.join, out.err, holding, member)
			default:
			}
			var blocked bool
			if err := pool.QueryRow(context.Background(), `select $2 = any(pg_blocking_pids($1))`, waiter, holding).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			return blocked
		})
	}
	// placed fails the test unless the plan is a placement with no wait: the production path past the lock.
	placed := func(t *testing.T, out planned) {
		t.Helper()
		if out.err != nil || out.join == nil || out.join.Waiting != "" {
			t.Fatalf("plan the join of unrecorded %s = %+v, %v; want a placement in %s's tree with no wait", member, out.join, out.err, root)
		}
	}

	t.Run("with no launch in flight the join of an unrecorded issue is placed", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		openTree(t, pool)
		_, ended := plan(t, pool)
		placed(t, testwait.Receive(t, "the join to be planned", ended))
	})

	t.Run("a join waits for the issue lock and sees the row its holder wrote", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		openTree(t, pool)
		holding, release := holder(t, pool, true)
		waiter, ended := plan(t, pool)
		waits(t, pool, waiter, holding, ended)
		if err := release(); err != nil {
			t.Fatalf("commit the row of %s: %v", member, err)
		}
		out := testwait.Receive(t, "the join to be planned", ended)
		const want = "the issue gained a record during admission"
		if out.err != nil || out.join == nil || out.join.Waiting != want {
			t.Fatalf("plan the join of %s after a row was committed under its issue lock = %+v, %v; want it waiting with %q",
				member, out.join, out.err, want)
		}
	})

	t.Run("a join that waited for a holder that wrote no row is placed", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		openTree(t, pool)
		holding, release := holder(t, pool, false)
		waiter, ended := plan(t, pool)
		waits(t, pool, waiter, holding, ended)
		if err := release(); err != nil {
			t.Fatalf("commit the issue lock's holder: %v", err)
		}
		placed(t, testwait.Receive(t, "the join to be planned", ended))
	})
}
