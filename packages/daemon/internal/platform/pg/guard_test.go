package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestThePoolRefusesANestedAcquire(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	raw, err := pgxpool.New(ctx, testdb.Database(t, "legion_pg_guard"))
	if err != nil {
		t.Fatal(err)
	}
	pool := Wrap(raw)
	t.Cleanup(pool.Close)
	tx, err := pool.BeginRaw(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if second, err := pool.BeginRaw(ctx, pgx.TxOptions{}); !errors.Is(err, poolguard.ErrNestedAcquire) {
		if second != nil {
			_ = second.Rollback(context.Background())
		}
		t.Fatalf("second acquire = %v, want ErrNestedAcquire", err)
	}
	var n int
	if err := pool.QueryRowText(ctx, "select 1").Scan(&n); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("query row while holding a connection = %v, want ErrNestedAcquire", err)
	}
	if _, err := pool.ExecText(ctx, "select 1"); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("exec while holding a connection = %v, want ErrNestedAcquire", err)
	}
}
