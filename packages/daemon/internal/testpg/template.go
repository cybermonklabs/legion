package testpg

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/daemontemplate"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var shared testdb.Template

const Project = "TEST"

func Clone(t testing.TB, prefix string) string {
	t.Helper()
	return shared.Clone(t, prefix)
}

// PreparedName prepares this run's immutable template without making a spare clone.
func PreparedName(t testing.TB) string {
	t.Helper()
	return shared.PreparedName(t)
}

// ClonePrepared clones a prepared daemon database; the first clone loads this process's SQL checks.
func ClonePrepared(t testing.TB, prefix, name string) string {
	t.Helper()
	return shared.ClonePrepared(t, prefix, name)
}

func CloneStore(t testing.TB, prefix string) *store.Store {
	t.Helper()
	st, err := store.OpenGated(context.Background(), Clone(t, prefix), pg.Gate{}, sqlcheck.Process)
	if err != nil {
		t.Fatalf("open the cloned database: %v", err)
	}
	st.Pool().UseProject(Project)
	t.Cleanup(st.Close)
	return st
}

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

func Counted(pool store.TxPool) store.TxPool {
	if raw, ok := pool.(*pgxpool.Pool); ok {
		return store.NewPool(raw)
	}
	return pool
}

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

var projectPools sync.Map

func OpenStore(ctx context.Context, dsn string) (*store.Store, error) {
	st, err := store.OpenGated(ctx, dsn, pg.Gate{}, sqlcheck.Process)
	if err != nil {
		return nil, err
	}
	ForProject(st.Pool())
	return st, nil
}

func TakeExclusive(ctx context.Context, tx pgx.Tx) error {
	if held := treelock.HeldOf(ctx); held == nil || held.Project() == "" {
		ctx = treelock.WithHeld(ctx, Project, pgx.ReadCommitted)
		defer treelock.HeldOf(ctx).End()
	}
	treelock.HeldOf(ctx).MarkRunner()
	return treelock.Take(ctx, tx, treelock.Exclusive())
}

func Held(t testing.TB, ctx context.Context) context.Context {
	t.Helper()
	ctx = treelock.WithHeld(ctx, Project, pgx.ReadCommitted)
	treelock.HeldOf(ctx).MarkRunner()
	t.Cleanup(treelock.HeldOf(ctx).End)
	return ctx
}

// Main runs run with the daemon's template: a Bazel snapshot's where the test's server holds one
// (daemontemplate.SnapshotName), or else one the process makes with daemontemplate.Migrate.
func Main(prefix string, run func() int) int {
	return shared.MainWith(prefix, testdb.Steps{
		Migrate:  daemontemplate.Migrate,
		Load:     loadChecks,
		Snapshot: daemontemplate.SnapshotName + "_missing",
	}, func() int { return sqlcheck.Check(run) })
}

func loadChecks(ctx context.Context, dsn string) error {
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open a database of the template's form: %w", err)
	}
	defer st.Close()
	return sqlcheck.Load(ctx, st.Pool())
}
