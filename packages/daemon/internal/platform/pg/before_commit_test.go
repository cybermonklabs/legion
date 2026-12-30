package pg

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestBeforeCommitHooksKeepOnlyReleasedSavepoints(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_before_commit")
	failed := errors.New("rollback the savepoint")
	var order []string
	hook := func(name string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			order = append(order, name)
			_, err := tx.Exec(ctx, "insert into statement_probe values ($1)", len(order))
			return err
		}
	}
	err := pool.Write(t.Context(), func(ctx context.Context, tx Tx) error {
		BeforeCommit(ctx, hook("first"))
		if err := tx.Savepoint(ctx, func(ctx context.Context, _ Tx) error {
			BeforeCommit(ctx, hook("rolled back"))
			return failed
		}); !errors.Is(err, failed) {
			return errors.New("the savepoint did not return its rollback")
		}
		if err := tx.Savepoint(ctx, func(ctx context.Context, _ Tx) error {
			BeforeCommit(ctx, hook("released"))
			return nil
		}); err != nil {
			return err
		}
		BeforeCommit(ctx, hook("last"))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(order, []string{"first", "released", "last"}) {
		t.Fatalf("before-commit hooks = %v", order)
	}
	if got := probeRows(t, pool); got != 3 {
		t.Fatalf("committed rows = %d, want 3", got)
	}
}

func TestBeforeCommitFailureRollsBackTheBodyAndCommitHooks(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_before_failure")
	failed := errors.New("refuse final publication")
	committed := false
	err := pool.Write(t.Context(), func(ctx context.Context, tx Tx) error {
		if _, err := tx.Exec(ctx, Write("insert into statement_probe values (1)")); err != nil {
			return err
		}
		OnCommit(ctx, func() { committed = true })
		BeforeCommit(ctx, func(context.Context, pgx.Tx) error { return failed })
		return nil
	})
	if !errors.Is(err, failed) || committed {
		t.Fatalf("transaction = %v, commit hook = %t", err, committed)
	}
	if got := probeRows(t, pool); got != 0 {
		t.Fatalf("committed rows = %d, want none", got)
	}
}
