package testpg

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var shared testdb.Template

// Project is the project whose barrier the transactions of a test's pool take (ForProject,
// CloneStore): a pool that names no project refuses every barrier (treelock.ErrNoHeld), as the
// daemon's does before its boot names cfg.Project. It is the project of the tests' fixtures
// (issues LEGION-<n>), as a daemon's pool names the project its issues are of: an exclusive write
// to a tree of another project runs again holding that project's barrier too (the fence's LGT04).
const Project = "LEGION"

// Clone returns a separate database carrying every migration. Main migrates one initial
// schema; testdb.Template clones it, bounds the pools, and waits for all cleanup.
func Clone(t testing.TB, prefix string) string {
	t.Helper()
	return shared.Clone(t, prefix)
}

// CloneStore opens a clone, closing its pool before the clone is dropped. Its pool's
// transactions take Project's barrier, and sqlcheck.Process sees its statements.
func CloneStore(t testing.TB, prefix string) *store.Store {
	t.Helper()
	st, err := store.OpenTraced(context.Background(), Clone(t, prefix), sqlcheck.Process)
	if err != nil {
		t.Fatalf("open the cloned database: %v", err)
	}
	st.Pool().UseProject(Project)
	t.Cleanup(st.Close)
	return st
}

// ClonePool opens a clone with the daemon's pool configuration, including its text rule;
// sqlcheck.Process sees its statements.
func ClonePool(t testing.TB, prefix string) *pgxpool.Pool {
	t.Helper()
	config, err := pg.PoolConfig(Clone(t, prefix))
	if err != nil {
		t.Fatalf("configure a pool on the cloned database: %v", err)
	}
	config.ConnConfig.Tracer = sqlcheck.Process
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

// ForProject is pool through Counted, naming Project as the project whose barrier its transactions
// take (store.Pool.UseProject): a pool that names no project refuses every barrier
// (treelock.ErrNoHeld). A daemon pool that names a project already keeps it, and any other pool is
// answered as it is.
func ForProject(pool store.TxPool) store.TxPool {
	counted := Counted(pool)
	if p, ok := counted.(*store.Pool); ok && p.Project() == "" {
		p.UseProject(Project)
	}
	return counted
}

// OpenStore is store.Open for a test that opens a store of its own on a database, its pool naming
// Project as the project whose barrier its transactions take (ForProject); sqlcheck.Process
// sees its statements.
func OpenStore(ctx context.Context, dsn string) (*store.Store, error) {
	st, err := store.OpenTraced(ctx, dsn, sqlcheck.Process)
	if err != nil {
		return nil, err
	}
	ForProject(st.Pool())
	return st, nil
}

// TakeExclusive takes the project barrier exclusive in tx, as a write the daemon runs under
// treelock.Exclusive does, so the writes of the code under test wait for tx: under ctx's held
// record where tx is a transaction of a pool that names its project, else under a record of
// Project's own. The test's transaction stands for the runner's (treelock.Held.MarkRunner). Every
// exclusive holder also takes the one lock every project's exclusive holders share, so a test of a
// daemon of another project waits for it too.
func TakeExclusive(ctx context.Context, tx pgx.Tx) error {
	if held := treelock.HeldOf(ctx); held == nil || held.Project() == "" {
		ctx = treelock.WithHeld(ctx, Project, pgx.ReadCommitted)
		defer treelock.HeldOf(ctx).End()
	}
	treelock.HeldOf(ctx).MarkRunner()
	if err := treelock.Take(ctx, tx, treelock.Exclusive()); err != nil {
		return err
	}
	// A test's exclusive holder writes the fixtures of any project (a CAPTURE tree through a
	// LEGION pool), so it clears the exclusive fence the take set, which would refuse those rows
	// (LGT04). A test of the fence takes its barrier through the store's runner instead.
	_, err := tx.Exec(ctx, "select set_config('legion.fence', '', true)")
	return err
}

// Held is ctx carrying a held record of Project, for a test that calls a function taking the
// barrier (treelifecycle, treelock) on a transaction it began itself rather than through the
// store, whose transactions carry their own: such a caller states its project, and its transaction
// stands for the runner's (treelock.Held.MarkRunner). The record ends with the test.
func Held(t testing.TB, ctx context.Context) context.Context {
	t.Helper()
	ctx = treelock.WithHeld(ctx, Project, pgx.ReadCommitted)
	treelock.HeldOf(ctx).MarkRunner()
	t.Cleanup(treelock.HeldOf(ctx).End)
	return ctx
}

// Main encloses the package's tests so their clones and initial schema are dropped before
// the process exits. A package with another TestMain wrapper composes them:
//
//	func TestMain(m *testing.M) { os.Exit(testpg.Main("legion_intake_test", func() int { return testnats.Main(m) })) }
//
// It reads the tables of tree state from the template once it is migrated (sqlcheck.Load), and
// fails the binary where sqlcheck.Process saw the daemon read tree state project-wide under a tree
// scope (sqlcheck.Check).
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
		return sqlcheck.Load(ctx, st.Pool())
	}, func() int { return sqlcheck.Check(run) })
}
