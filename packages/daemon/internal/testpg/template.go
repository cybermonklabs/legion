package testpg

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

var shared testdb.Template

// Clone returns a separate database carrying every migration. Main migrates one initial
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
	config, err := store.PoolConfig(Clone(t, prefix))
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

// Main encloses the package's tests so their clones and initial schema are dropped before
// the process exits. A package with another TestMain wrapper composes them:
//
//	func TestMain(m *testing.M) { os.Exit(testpg.Main("legion_intake_test", func() int { return testnats.Main(m) })) }
func Main(prefix string, run func() int) int {
	return shared.Main(prefix, func(ctx context.Context, dsn string) error {
		st, err := store.Open(ctx, dsn)
		if err != nil {
			return fmt.Errorf("open the template database: %w", err)
		}
		defer st.Close()
		_, err = st.Migrate(ctx)
		return err
	}, run)
}

// MainWithStock is Main with the template's stock on: from a prefix's second Clone on, a test takes
// a clone made before it asked, of the k the template keeps ready for each prefix
// (testdb.Template.KeepReady). A package whose tests run k at a time turns it on with that k.
func MainWithStock(prefix string, k int, run func() int) int {
	shared.KeepReady(k)
	return Main(prefix, run)
}
