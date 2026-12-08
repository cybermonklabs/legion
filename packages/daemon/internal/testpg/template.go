package testpg

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost/setunset"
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

// CloneStore opens a clone, closing its pool before the clone is dropped. Its pool takes the copy
// policy (CopyPolicy) before it opens.
func CloneStore(t testing.TB, prefix string) *store.Store {
	t.Helper()
	st, err := store.OpenConfiguredForTest(context.Background(), Clone(t, prefix), shared.CopyPolicy())
	if err != nil {
		t.Fatalf("open the cloned database: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// ClonePool opens a clone with the daemon's pool configuration, including its text rule, and the
// copy policy (CopyPolicy) made after it, before the pool opens.
func ClonePool(t testing.TB, prefix string) *pgxpool.Pool {
	t.Helper()
	config, err := store.PoolConfigConfiguredForTest(Clone(t, prefix), shared.CopyPolicy())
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

// CopyPolicy is the change Main fixed for each pool the package's tests open on its databases,
// before the pool opens: testdb.PingEveryAcquireForTest in a copy of the test binary that
// setunset.Run started, in either mode (setunset.InCopy), so those pools ping on every acquire in
// both copies alike, and nil in every other run, where each pool keeps its own policy (the daemon
// store's, PoolConfig's). The template's admin pool, its migrate's store, CloneStore and ClonePool
// take it, and so does each helper of a package whose scenario compares its pools
// (store.OpenConfiguredForTest, testdb.NewPoolConfiguredForTest).
func CopyPolicy() func(*pgxpool.Config) { return shared.CopyPolicy() }

// Main encloses the package's tests so their clones and initial schema are dropped before
// the process exits. Before anything opens a pool it fixes the copy policy (CopyPolicy), once. A
// package with another TestMain wrapper composes them:
//
//	func TestMain(m *testing.M) { os.Exit(testpg.Main("legion_intake_test", func() int { return testnats.Main(m) })) }
func Main(prefix string, run func() int) int {
	if setunset.InCopy() {
		if err := shared.SetCopyPolicy(testdb.PingEveryAcquireForTest); err != nil {
			fmt.Fprintf(os.Stderr, "testpg: %v\n", err)
			return 2
		}
	}
	return shared.Main(prefix, func(ctx context.Context, dsn string) error {
		st, err := store.OpenConfiguredForTest(ctx, dsn, shared.CopyPolicy())
		if err != nil {
			return fmt.Errorf("open the template database: %w", err)
		}
		defer st.Close()
		_, err = st.Migrate(ctx)
		return err
	}, run)
}
