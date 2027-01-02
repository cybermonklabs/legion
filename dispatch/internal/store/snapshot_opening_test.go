//go:build testhooks

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/poolguard"
)

type snapshotAcquireTrace struct {
	*sentTrips
	before func()
}

func (s *snapshotAcquireTrace) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if s.before != nil {
		before := s.before
		s.before = nil
		before()
	}
	return ctx
}

func TestReadSnapshotSendsTheOpeningBatchThatItJudged(t *testing.T) {
	t.Parallel()
	trace := &snapshotAcquireTrace{sentTrips: &sentTrips{}}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	first := &pgx.Batch{}
	var got int
	item := first.Queue("select $1::int", 7)
	item.QueryRow(func(row pgx.Row) error { return row.Scan(&got) })
	trace.before = func() {
		item.SQL = "select pg_advisory_xact_lock(7304)"
		item.Arguments[0] = 99
	}
	read, err := database.Pool.ReadSnapshot(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Rollback(context.Background())
	if trace.before != nil {
		t.Fatal("the acquisition callback never ran")
	}
	if got != 7 {
		t.Fatalf("the private opening batch answered %d, want the judged argument 7", got)
	}
	if err := read.Commit(t.Context(), &pgx.Batch{}); err != nil {
		t.Fatal(err)
	}
}

func TestATakenReadSnapshotKeepsItsConnectionUntilRelease(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	})
	for _, closing := range []bool{false, true} {
		ctx := poolguard.WithTransactionTracking(t.Context())
		read, err := database.Pool.TakeReadSnapshot(ctx, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer read.Release(context.Background())
		before := read.Tx()
		if BackendPID(before) != 0 || TxStatus(before) != 'I' || ConnClosed(before) {
			t.Fatal("a Snapshot before Begin reports a connection")
		}
		if _, err := before.Exec(ctx, "select 1"); !errors.Is(err, pgx.ErrTxClosed) {
			t.Fatalf("before Begin: %v, want ErrTxClosed", err)
		}
		if !poolguard.HoldsPooledConnection(ctx) || database.Pool.Stat().AcquiredConns() != 1 {
			t.Fatal("take acquired no marked connection")
		}
		if err := read.Begin(ctx, &pgx.Batch{}); err != nil {
			t.Fatal(err)
		}
		tx := read.Tx()
		last := &pgx.Batch{}
		if closing {
			last.Queue("select 1")
		}
		if err := read.Commit(ctx, last); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "select 1"); !errors.Is(err, pgx.ErrTxClosed) {
			t.Fatalf("after Commit: %v, want ErrTxClosed", err)
		}
		if !poolguard.HoldsPooledConnection(ctx) || database.Pool.Stat().AcquiredConns() != 1 {
			t.Fatal("commit returned the connection before Release")
		}
		read.Release(ctx)
		if poolguard.HoldsPooledConnection(ctx) || database.Pool.Stat().AcquiredConns() != 0 {
			t.Fatal("Release kept the connection")
		}
		if _, err := read.Tx().Exec(ctx, "select 1"); !errors.Is(err, pgx.ErrTxClosed) {
			t.Fatalf("after Release: %v, want ErrTxClosed", err)
		}
		if ended := read.Tx(); BackendPID(ended) != 0 || TxStatus(ended) != 'I' || ConnClosed(ended) {
			t.Fatal("a Snapshot after Release reports a connection")
		}
	}
}

func TestASnapshotRefusesAnIsolationDowngradeBeforeItsFirstRead(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(*pgxpool.Config) {})
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, "create table snapshot_isolation_rows (id int)"); err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{
		"set local transaction_isolation = 'read committed'",
		`set "TRANSACTION_ISOLATION" = 'read committed'`,
		`set local U&"transaction\005Fisolation" = 'read committed'`,
	} {
		t.Run(setting, func(t *testing.T) {
			tx, err := database.Pool.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			var refused *SnapshotError
			if _, err := tx.Exec(ctx, setting); !errors.As(err, &refused) {
				t.Errorf("isolation setting answered %v, want SnapshotError", err)
			}
			var before, after int
			if err := tx.QueryRow(ctx, "select count(*) from snapshot_isolation_rows").Scan(&before); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, "insert into snapshot_isolation_rows values (1)"); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, "select count(*) from snapshot_isolation_rows").Scan(&after); err != nil {
				t.Fatal(err)
			}
			if before != after {
				t.Errorf("the Snapshot changed from %d to %d rows after a concurrent commit", before, after)
			}
		})
	}
}
