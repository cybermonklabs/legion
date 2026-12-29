package pg

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
	"github.com/jackc/pgx/v5"
)

type forgedLockQuery struct{}

func (forgedLockQuery) RewriteQuery(context.Context, *pgx.Conn, string, []any) (string, []any, error) {
	return "select pg_advisory_xact_lock(1208099)", nil, nil
}

func lockOptions() []struct {
	name string
	arg  any
} {
	return []struct {
		name string
		arg  any
	}{
		{"rewriter", forgedLockQuery{}},
		{"query mode", pgx.QueryExecModeSimpleProtocol},
		{"result formats", pgx.QueryResultFormats{0}},
		{"result formats by oid", pgx.QueryResultFormatsByOID{23: 0}},
		{"named args", pgx.NamedArgs{"value": 1}},
		{"strict named args", pgx.StrictNamedArgs{"value": 1}},
	}
}

func TestLockRejectsQueryOptionsAndRewritersBeforeSending(t *testing.T) {
	t.Parallel()
	pool, sent := tracedPool(t, "legion_pg_lock_options")
	ctx := poolguard.WithTransactionTracking(context.Background())
	for _, row := range lockOptions() {
		for _, each := range []bool{false, true} {
			name := row.name
			if each {
				name += "/each"
			}
			t.Run(name, func(t *testing.T) {
				before := len(sent.with("pg_advisory"))
				err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
					statement := Lock(KeyIntakeGiveUpNotice, row.arg)
					if each {
						statement = LockEach(KeyOutboxLifecycle, row.arg, 1)
					}
					_, err := tx.Exec(ctx, statement)
					return err
				})
				if err == nil {
					t.Errorf("lock accepted %s", name)
				}
				if after := sent.with("pg_advisory"); len(after) != before {
					t.Errorf("lock sent SQL for %s: %q", name, after[before:])
				}
			})
		}
	}
	before := len(sent.with("pg_advisory"))
	if err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		_, err := tx.Exec(ctx, Lock(KeyIntakeGiveUpNotice, "LEGION"))
		return err
	}); err != nil {
		t.Fatalf("valid bound argument was refused: %v", err)
	}
	if got := len(sent.with("pg_advisory")); got != before+1 {
		t.Fatalf("valid lock produced %d traced sends, want 1", got-before)
	}
}

func TestRawLockHelpersRejectQueryOptionsAndRewritersBeforeSending(t *testing.T) {
	t.Parallel()
	pool, sent := tracedPool(t, "legion_pg_raw_lock_options")
	ctx := poolguard.WithTransactionTracking(context.Background())
	for _, row := range lockOptions() {
		for _, each := range []bool{false, true} {
			name := row.name
			if each {
				name += "/each"
			}
			t.Run(name, func(t *testing.T) {
				before := len(sent.with("pg_advisory"))
				err := TransactRaw(ctx, begins{pool}, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
					if each {
						return TakeLockEach(ctx, tx, KeyOutboxLifecycle, row.arg, 1)
					}
					return TakeLock(ctx, tx, KeyIntakeGiveUpNotice, row.arg)
				})
				if err == nil {
					t.Errorf("raw lock accepted %s", name)
				}
				if after := sent.with("pg_advisory"); len(after) != before {
					t.Errorf("raw lock sent SQL for %s: %q", name, after[before:])
				}
			})
		}
	}
	before := len(sent.with("pg_advisory"))
	if err := TransactRaw(ctx, begins{pool}, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		return TakeLock(ctx, tx, KeyIntakeGiveUpNotice, "LEGION")
	}); err != nil {
		t.Fatalf("valid raw lock argument was refused: %v", err)
	}
	if got := len(sent.with("pg_advisory")); got != before+1 {
		t.Fatalf("valid raw lock produced %d traced sends, want 1", got-before)
	}
}

func TestSessionLockHelpersRejectQueryOptionsAndRewritersBeforeSending(t *testing.T) {
	t.Parallel()
	pool, sent := tracedPool(t, "legion_pg_session_lock_options")
	ctx := poolguard.WithTransactionTracking(context.Background())
	conn, release, err := pool.AcquireUngated(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer conn.Release()
	for _, row := range lockOptions() {
		t.Run("TryLock/"+row.name, func(t *testing.T) {
			before := len(sent.with("advisory"))
			if _, err := TryLock(ctx, conn, KeyMergeRead, row.arg); err == nil {
				t.Errorf("TryLock accepted %s", row.name)
			}
			if after := sent.with("advisory"); len(after) != before {
				t.Errorf("TryLock sent SQL for %s: %q", row.name, after[before:])
			}
		})
		t.Run("Unlock/"+row.name, func(t *testing.T) {
			before := len(sent.with("advisory"))
			if _, err := Unlock(ctx, conn, KeyMergeRead, row.arg); err == nil {
				t.Errorf("Unlock accepted %s", row.name)
			}
			if after := sent.with("advisory"); len(after) != before {
				t.Errorf("Unlock sent SQL for %s: %q", row.name, after[before:])
			}
		})
	}
	if took, err := TryLock(ctx, conn, KeyMergeRead); err != nil || !took {
		t.Fatalf("a valid TryLock = %v, %v; want it taken", took, err)
	}
	if unlocked, err := Unlock(ctx, conn, KeyMergeRead); err != nil || !unlocked {
		t.Fatalf("a valid Unlock = %v, %v; want it released", unlocked, err)
	}
}
