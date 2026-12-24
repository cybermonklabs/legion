package treelock_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// A tree-scope take waits on the project barrier before it takes any tree key (legion_take_trees
// takes the barrier shared, then each tree's key): while an exclusive holder holds the barrier, the
// take waits on it holding no tree key. The order of locks is the barrier, then the tree and
// pull-request keys, then the rows.
func TestATreeScopeTakeWaitingOnTheBarrierHoldsNoTreeKey(t *testing.T) {
	t.Parallel()
	pool := testpg.CloneStore(t, "legion_treelock_test").Pool()
	ctx := context.Background()
	holder, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := treelock.HoldExclusiveForTests(ctx, holder, "project"); err != nil {
		t.Fatal(err)
	}
	waiting, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = waiting.Rollback(context.Background()) }()
	var pid int32
	if err := waiting.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	scoped := runnerHeld(ctx, "project", pgx.ReadCommitted)
	defer treelock.HeldOf(scoped).End()
	done := make(chan error, 1)
	go func() { done <- treelock.Take(scoped, waiting, treelock.ForTrees("A", "B")) }()
	testwait.WithinPolling(t, testpg.BarrierWaitBound, testwait.Poll, "the tree-scope take to wait on the project barrier", func() bool {
		var waits bool
		err := holder.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and locktype = 'advisory' and not granted
			and classid = 1208004 and objsubid = 2)`, pid).Scan(&waits)
		return err == nil && waits
	})
	var keys int
	if err := holder.QueryRow(ctx, `select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and granted and classid = 1208003`,
		pid).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	if keys != 0 {
		t.Errorf("while it waited on the project barrier the tree-scope take held %d tree keys, want none: the barrier comes before the tree keys", keys)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the tree-scope take once the barrier was let go: %v", err)
	}
}
