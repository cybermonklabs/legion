package pg

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/poolguard"
)

// setting is a setting of the transaction tx runs in.
func setting(ctx context.Context, t *testing.T, tx Tx, name string) string {
	t.Helper()
	var value string
	if err := tx.QueryRow(ctx, Observe("select current_setting($1)", name)).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestTheTypedTransactionRunsInTheModeAndClassItsCallNames(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_typed_mode")
	ctx := InClass(poolguard.WithTransactionTracking(context.Background()), ClassOutbox)

	err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		if got := setting(ctx, t, tx, "transaction_isolation"); got != "read committed" {
			t.Errorf("Write's isolation = %q, want read committed", got)
		}
		if got := setting(ctx, t, tx, "transaction_read_only"); got != "off" || tx.ReadOnly() {
			t.Errorf("Write's transaction_read_only = %q, ReadOnly = %v, want off and false", got, tx.ReadOnly())
		}
		if tx.Class() != ClassOutbox {
			t.Errorf("Write's class = %s, want %s", tx.Class(), ClassOutbox)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for iso, want := range map[Isolation]string{ReadCommitted: "read committed", RepeatableRead: "repeatable read", Serializable: "serializable"} {
		err := pool.Read(InClass(ctx, ClassAPI), iso, func(ctx context.Context, tx Tx) error {
			if got := setting(ctx, t, tx, "transaction_isolation"); got != want {
				t.Errorf("Read(%d)'s isolation = %q, want %q", iso, got, want)
			}
			if got := setting(ctx, t, tx, "transaction_read_only"); got != "on" || !tx.ReadOnly() {
				t.Errorf("Read(%d)'s transaction_read_only = %q, ReadOnly = %v, want on and true", iso, got, tx.ReadOnly())
			}
			if tx.Class() != ClassAPI {
				t.Errorf("Read's class = %s, want %s", tx.Class(), ClassAPI)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.Read(ctx, Isolation(9), func(context.Context, Tx) error { return nil }); err == nil {
		t.Fatal("Read at an isolation level that does not exist ran")
	}
	if FromRaw(nil, ClassFacts).Class() != ClassFacts {
		t.Fatal("FromRaw does not keep the class its call names")
	}
}

func TestATypedWriteJoinsTheOpenTransactionOfAnOldOpener(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_typed_join")
	ctx := poolguard.WithTransactionTracking(context.Background())
	door := &testPool{pool}
	var hooks []string

	// A typed write inside an old opener's transaction joins it: both rows commit together, and the
	// hooks of both run once it committed.
	err := TransactRaw(ctx, door, pgx.TxOptions{}, func(ctx context.Context, raw pgx.Tx) error {
		if _, err := raw.Exec(ctx, "insert into statement_probe values (1)"); err != nil {
			return err
		}
		OnCommit(ctx, func() { hooks = append(hooks, "door") })
		return pool.Write(ctx, func(ctx context.Context, tx Tx) error {
			if _, err := tx.Exec(ctx, Write("insert into statement_probe values (2)")); err != nil {
				return err
			}
			OnCommit(ctx, func() { hooks = append(hooks, "typed") })
			if n := probeRows(t, pool); n != 0 {
				t.Errorf("another connection reads %d rows before the commit, want 0", n)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("a typed write inside an old opener's transaction = %v, want it joined", err)
	}
	if n := probeRows(t, pool); n != 2 || len(hooks) != 2 {
		t.Fatalf("rows = %d, hooks = %v, want 2 rows and both hooks", n, hooks)
	}

	// A typed write that fails inside the open transaction rolls back to its savepoint: its row and
	// its hook are cut, and the old opener's row commits.
	hooks = nil
	planted := errors.New("planted")
	err = TransactRaw(ctx, door, pgx.TxOptions{}, func(ctx context.Context, raw pgx.Tx) error {
		if _, err := raw.Exec(ctx, "insert into statement_probe values (3)"); err != nil {
			return err
		}
		failed := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
			if _, err := tx.Exec(ctx, Write("insert into statement_probe values (4)")); err != nil {
				return err
			}
			OnCommit(ctx, func() { hooks = append(hooks, "cut") })
			return planted
		})
		if !errors.Is(failed, planted) {
			t.Errorf("the failed join = %v, want the planted error", failed)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var four int
	if err := pool.QueryRowText(context.Background(), "select count(*) from statement_probe where id = 4").Scan(&four); err != nil {
		t.Fatal(err)
	}
	if n := probeRows(t, pool); n != 3 || four != 0 || len(hooks) != 0 {
		t.Fatalf("rows = %d, rows of the failed join = %d, hooks = %v, want 3, 0 and none", n, four, hooks)
	}

	// A typed read inside an open write is refused, as a store door's read is: a join keeps the
	// open transaction's access mode.
	err = TransactRaw(ctx, door, pgx.TxOptions{}, func(ctx context.Context, _ pgx.Tx) error {
		return pool.Read(ctx, ReadCommitted, func(context.Context, Tx) error { return nil })
	})
	if !errors.Is(err, ErrJoinOfOtherOptions) {
		t.Fatalf("a typed read inside an open write = %v, want ErrJoinOfOtherOptions", err)
	}
}

func TestASavepointThatFailsRollsBackItsRowsAndItsHooks(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_typed_savepoint")
	ctx := poolguard.WithTransactionTracking(context.Background())
	planted := errors.New("planted")
	var hooks []string
	err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		if _, err := tx.Exec(ctx, Write("insert into statement_probe values (1)")); err != nil {
			return err
		}
		kept := tx.Savepoint(ctx, func(ctx context.Context, tx Tx) error {
			OnCommit(ctx, func() { hooks = append(hooks, "kept") })
			_, err := tx.Exec(ctx, Write("insert into statement_probe values (2)"))
			return err
		})
		cut := tx.Savepoint(ctx, func(ctx context.Context, tx Tx) error {
			OnCommit(ctx, func() { hooks = append(hooks, "cut") })
			if _, err := tx.Exec(ctx, Write("insert into statement_probe values (3)")); err != nil {
				return err
			}
			return planted
		})
		if kept != nil || !errors.Is(cut, planted) {
			t.Errorf("savepoints = %v and %v, want nil and the planted error", kept, cut)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := probeRows(t, pool); n != 2 || len(hooks) != 1 || hooks[0] != "kept" {
		t.Fatalf("rows = %d, hooks = %v, want 2 and only the kept savepoint's hook", n, hooks)
	}
}

// OnCommitOnce runs the first hook of a key once at the commit, whatever later registrations of an
// equal key the transaction makes; a savepoint that fails forgets the keys it registered with its
// hooks, so a later registration of that key runs. The control: OnCommit in place of
// OnCommitOnce runs both registrations of "a".
func TestOnCommitOnceRunsOneHookPerKeyAndForgetsAFailedSavepointsKeys(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_commit_once")
	ctx := poolguard.WithTransactionTracking(context.Background())
	planted := errors.New("planted")
	var hooks []string
	err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		OnCommitOnce(ctx, "a", func() { hooks = append(hooks, "a first") })
		OnCommitOnce(ctx, "a", func() { hooks = append(hooks, "a again") })
		cut := tx.Savepoint(ctx, func(ctx context.Context, tx Tx) error {
			OnCommitOnce(ctx, "b", func() { hooks = append(hooks, "b cut") })
			return planted
		})
		if !errors.Is(cut, planted) {
			t.Errorf("the failing savepoint = %v, want the planted error", cut)
		}
		OnCommitOnce(ctx, "b", func() { hooks = append(hooks, "b after the cut") })
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a first", "b after the cut"}; !slices.Equal(hooks, want) {
		t.Fatalf("hooks = %v, want %v", hooks, want)
	}
}
