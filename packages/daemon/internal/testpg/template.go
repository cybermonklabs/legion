package testpg

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"sync"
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

// ClonePrepared clones a prepared daemon database and loads this process's SQL checks from it.
func ClonePrepared(t testing.TB, prefix, name string) string {
	t.Helper()
	dsn := shared.ClonePrepared(t, prefix, name)
	ctx := t.Context()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the cloned template: %v", err)
	}
	defer st.Close()
	if err := sqlcheck.Load(ctx, st.Pool()); err != nil {
		t.Fatal(err)
	}
	return dsn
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

const bazelTemplate = "legion_daemon_test_template"

func Main(prefix string, run func() int) int {
	check := func() int { return sqlcheck.Check(run) }
	if os.Getenv("LEGION_TEST_PG_SNAPSHOT") == "1" {
		return shared.MainPrepared(prefix, bazelTemplate, store.SchemaDigest, loadCatalog, check)
	}
	return shared.Main(prefix, migrateAndLoadCatalog, check)
}

func BuildBazelTemplate(socketDir string) error {
	ctx := context.Background()
	server := url.URL{
		Scheme:   "postgres",
		User:     url.User("postgres"),
		Path:     "/postgres",
		RawQuery: url.Values{"host": {socketDir}, "sslmode": {"disable"}}.Encode(),
	}
	admin, err := pgx.Connect(ctx, server.String())
	if err != nil {
		return fmt.Errorf("open snapshot PostgreSQL server: %w", err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "create database "+bazelTemplate+" strategy file_copy"); err != nil {
		return fmt.Errorf("create daemon template: %w", err)
	}
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(bazelTemplate)); err != nil {
		return fmt.Errorf("turn JIT off on daemon template: %w", err)
	}
	server.Path = "/" + bazelTemplate
	st, err := store.Open(ctx, server.String())
	if err != nil {
		return fmt.Errorf("open daemon template: %w", err)
	}
	defer st.Close()
	if err := migrateAndIndex(ctx, st); err != nil {
		return err
	}
	digest, err := store.SchemaDigest()
	if err != nil {
		return fmt.Errorf("identify daemon template: %w", err)
	}
	if _, err := admin.Exec(ctx, "comment on database "+bazelTemplate+" is '"+digest+"'"); err != nil {
		return fmt.Errorf("mark daemon template: %w", err)
	}
	return nil
}

func migrateAndIndex(ctx context.Context, st *store.Store) error {
	if _, err := st.Migrate(ctx); err != nil {
		return err
	}
	return st.BuildClaimIndexes(ctx)
}

func migrateAndLoadCatalog(ctx context.Context, dsn string) error {
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := migrateAndIndex(ctx, st); err != nil {
		return err
	}
	return sqlcheck.Load(ctx, st.Pool())
}

func loadCatalog(ctx context.Context, dsn string) error {
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	return sqlcheck.Load(ctx, st.Pool())
}
