package testpg

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

var shared testdb.Template

// Clone returns a separate database carrying the head's schema (Main). Main builds one initial
// schema; testdb.Template clones it, bounds the pools, and waits for all cleanup.
func Clone(t testing.TB, prefix string) string {
	t.Helper()
	return shared.Clone(t, prefix)
}

// CloneStore opens a clone, closing its pool before the clone is dropped.
func CloneStore(t testing.TB, prefix string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), Clone(t, prefix))
	if err != nil {
		t.Fatalf("open the cloned database: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// ClonePool opens a clone with the daemon's pool configuration, including its text rule.
func ClonePool(t testing.TB, prefix string) *pgxpool.Pool {
	t.Helper()
	config, err := pg.PoolConfig(Clone(t, prefix))
	if err != nil {
		t.Fatalf("configure a pool on the cloned database: %v", err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool on the cloned database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// Counted routes a raw fixture pool through the daemon's counted hand-out.
func Counted(pool store.TxPool) store.TxPool {
	if raw, ok := pool.(*pgxpool.Pool); ok {
		return store.NewPool(raw)
	}
	return pool
}

// Main encloses the package's tests so their clones and initial schema are dropped before
// the process exits. The initial schema is the head's: every migration, then the indexes of
// claims the daemon builds once it serves (store.Store.BuildClaimIndexes). A package with another
// TestMain wrapper composes them:
//
//	func TestMain(m *testing.M) { os.Exit(testpg.Main("legion_intake_test", func() int { return testnats.Main(m) })) }
func Main(prefix string, run func() int) int {
	return shared.Main(prefix, func(ctx context.Context, dsn string) error {
		st, err := store.Open(ctx, dsn)
		if err != nil {
			return fmt.Errorf("open the template database: %w", err)
		}
		defer st.Close()
		if _, err := st.Migrate(ctx); err != nil {
			return err
		}
		return st.BuildClaimIndexes(ctx)
	}, run)
}
