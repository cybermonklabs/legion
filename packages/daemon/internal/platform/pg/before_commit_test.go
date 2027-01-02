package pg

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestSetBeforeCommitSeesTheFinalStateAfterSavepoints(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_before_commit")
	failed := errors.New("rollback the savepoint")
	insert := func(ctx context.Context, tx Tx, id int) error {
		_, err := tx.Exec(ctx, Write("insert into statement_probe values ($1)", id))
		return err
	}
	var seen [][]int
	pool.SetBeforeCommit(func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "select id from statement_probe order by id")
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return err
		}
		seen = append(seen, ids)
		_, err = tx.Exec(ctx, "insert into statement_probe values (5)")
		return err
	})
	err := pool.Write(t.Context(), func(ctx context.Context, tx Tx) error {
		if err := insert(ctx, tx, 1); err != nil {
			return err
		}
		if err := tx.Savepoint(ctx, func(ctx context.Context, tx Tx) error {
			if err := insert(ctx, tx, 2); err != nil {
				return err
			}
			return failed
		}); !errors.Is(err, failed) {
			return errors.New("the savepoint did not return its rollback")
		}
		if err := tx.Savepoint(ctx, func(ctx context.Context, tx Tx) error { return insert(ctx, tx, 3) }); err != nil {
			return err
		}
		return insert(ctx, tx, 4)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || !slices.Equal(seen[0], []int{1, 3, 4}) {
		t.Fatalf("the before-commit hook's runs saw the rows %v, want one run that saw [1 3 4]", seen)
	}
	if got := probeRows(t, pool); got != 4 {
		t.Fatalf("committed rows = %d, want the 3 the hook saw and its own", got)
	}
}

func TestCommitCheckFollowsHooksAndSavepoints(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_before_failure")
	failed := errors.New("refuse final publication")
	committed := false
	var order []string
	pool.SetBeforeCommit(func(context.Context, pgx.Tx) error {
		order = append(order, "hook")
		return nil
	})
	err := pool.Write(t.Context(), func(ctx context.Context, tx Tx) error {
		if _, err := tx.Exec(ctx, Write("insert into statement_probe values (1)")); err != nil {
			return err
		}
		OnCommit(ctx, func() { committed = true })
		if err := tx.Savepoint(ctx, func(inner context.Context, _ Tx) error {
			CheckAtCommit(inner, func(context.Context) error {
				order = append(order, "discarded")
				return failed
			})
			return failed
		}); !errors.Is(err, failed) {
			return errors.New("expected a rolled back savepoint")
		}
		if err := tx.Savepoint(ctx, func(inner context.Context, _ Tx) error {
			CheckAtCommit(inner, func(context.Context) error {
				order = append(order, "check")
				return failed
			})
			return nil
		}); err != nil {
			return err
		}
		return nil
	})
	if !errors.Is(err, failed) || committed || !slices.Equal(order, []string{"hook", "check"}) || probeRows(t, pool) != 0 {
		t.Fatal("final observation did not fence the outer commit after all hooks")
	}
}

func TestSetBeforeCommitFailureRollsBackTheBodyAndCommitHooks(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_before_failure")
	failed := errors.New("refuse final publication")
	committed := false
	pool.SetBeforeCommit(func(context.Context, pgx.Tx) error { return failed })
	err := pool.Write(t.Context(), func(ctx context.Context, tx Tx) error {
		if _, err := tx.Exec(ctx, Write("insert into statement_probe values (1)")); err != nil {
			return err
		}
		OnCommit(ctx, func() { committed = true })
		return nil
	})
	if !errors.Is(err, failed) || committed {
		t.Fatalf("transaction = %v, commit hook = %t", err, committed)
	}
	if got := probeRows(t, pool); got != 0 {
		t.Fatalf("committed rows = %d, want none", got)
	}
}
