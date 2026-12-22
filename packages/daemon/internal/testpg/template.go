package testpg

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
// daemon's does before its boot names cfg.Project.
const Project = "LEGION"

// Clone returns a separate database carrying the head's schema (Main). Main builds one initial
// schema; testdb.Template clones it, bounds the pools, and waits for all cleanup.
func Clone(t testing.TB, prefix string) string {
	t.Helper()
	dsn := shared.Clone(t, prefix)
	t.Cleanup(func() {
		ctx := context.Background()
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			t.Errorf("open the clone to read pull request writes: %v", err)
			return
		}
		defer pool.Close()
		violations, err := sqlcheck.BaseStateViolations(ctx, pool)
		var pgErr *pgconn.PgError
		switch {
		case errors.As(err, &pgErr) && pgErr.Code == "42P01":
			t.Logf("the clone holds no pull request write log: %v", err)
		case err != nil:
			t.Errorf("read the clone's pull request writes: %v", err)
		}
		for _, violation := range violations {
			t.Error(violation)
		}
	})
	return dsn
}

// CloneStore opens a clone, closing its pool before the clone is dropped. Its pool's
// transactions take Project's barrier, and sqlcheck.Process sees its statements.
func CloneStore(t testing.TB, prefix string, opts ...pg.Option) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), Clone(t, prefix), append(opts, pg.WithTracer(sqlcheck.Process))...)
	if err != nil {
		t.Fatalf("open the cloned database: %v", err)
	}
	st.Pool().UseProject(Project)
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
	config.ConnConfig.Tracer = sqlcheck.Process
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool on the cloned database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// OpenPool opens a pool on a test's existing clone and traces its statements.
func OpenPool(t testing.TB, dsn string) *pgxpool.Pool {
	t.Helper()
	config, err := pg.PoolConfig(dsn)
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
// (treelock.ErrNoHeld). It answers one daemon pool for each raw fixture pool, as the daemon runs one
// pool: the workflow core's runner opens its own transaction inside a fact's (corerun's Apply),
// which joins the fact's only on the same pool (pg.ErrTransactionOnAnotherPool), and the writes of
// one database wait in that one pool's fact gate. A daemon pool that names a project already keeps
// it, and any other pool is answered as it is.
func ForProject(pool store.TxPool) store.TxPool {
	if raw, ok := pool.(*pgxpool.Pool); ok {
		if counted, ok := projectPools.Load(raw); ok {
			return counted.(*store.Pool)
		}
		counted := store.NewPool(raw)
		counted.UseProject(Project)
		stored, _ := projectPools.LoadOrStore(raw, counted)
		return stored.(*store.Pool)
	}
	if p, ok := pool.(*store.Pool); ok && p.Project() == "" {
		p.UseProject(Project)
	}
	return pool
}

// projectPools holds the daemon pool ForProject answered for each raw fixture pool.
var projectPools sync.Map

// OpenStore is store.Open for a test that opens a store of its own on a database, its pool naming
// Project as the project whose barrier its transactions take (ForProject); sqlcheck.Process
// sees its statements.
func OpenStore(ctx context.Context, dsn string, opts ...pg.Option) (*store.Store, error) {
	st, err := store.Open(ctx, dsn, append(opts, pg.WithTracer(sqlcheck.Process))...)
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
	return treelock.Take(ctx, tx, treelock.Exclusive())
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
		if err := st.BuildClaimIndexes(ctx); err != nil {
			return err
		}
		if err := sqlcheck.Load(ctx, st.Pool()); err != nil {
			return err
		}
		return sqlcheck.InstallBaseStateLog(ctx, st.Pool())
	}, func() int { return sqlcheck.Check(run) })
}
