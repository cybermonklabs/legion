package store

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
	"github.com/jackc/pgx/v5"
)

//go:noinline
func beginThrough(ctx context.Context, pool *Pool) error {
	_, err := pool.BeginTx(ctx, pgx.TxOptions{})
	return err
}

//go:noinline
func askThroughFromA(ctx context.Context, pool *Pool) error { return beginThrough(ctx, pool) }

//go:noinline
func askThroughFromB(ctx context.Context, pool *Pool) error { return beginThrough(ctx, pool) }

func TestRefusalsThroughAForwarderTheCompilerKeepsWholeLogOneLineEach(t *testing.T) {
	t.Parallel()
	store := storeWith(t, map[string]string{"pool_max_conns": "1"})
	pool := store.Pool()
	logged := captureLog(t, pool)

	ctx := poolguard.WithTransactionTracking(context.Background())
	if err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "select 1"); err != nil {
			return err
		}
		asking, cancel := context.WithTimeout(ctx, refusalBound)
		defer cancel()
		for range 2 {
			if err := askThroughFromA(asking, pool); !errors.Is(err, poolguard.ErrNestedAcquire) {
				t.Fatalf("caller A's transaction through the forwarder = %v, want %v", err, poolguard.ErrNestedAcquire)
			}
			refusalsLogged(t, logged, 1)
		}
		if err := askThroughFromB(asking, pool); !errors.Is(err, poolguard.ErrNestedAcquire) {
			t.Fatalf("caller B's transaction through the forwarder = %v, want %v", err, poolguard.ErrNestedAcquire)
		}
		refusalsLogged(t, logged, 2)
		return nil
	}); err != nil {
		t.Fatalf("the holding transaction: %v", err)
	}
}
