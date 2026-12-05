package testdb

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Template migrates one database and gives every test a separate file-copy clone. The caller
// supplies the migration because this package must not import internal/store: the store's own
// tests import this package, so that import would be a cycle.
// A file copy avoids writing the schema into WAL for every test; asynchronous drops share
// checkpoints without making the next test wait behind all of its predecessors' drops.
type Template struct {
	prefix    string
	migrate   func(context.Context, string) error
	dropSlots chan struct{}

	once     sync.Once
	err      error
	server   string
	admin    *pgxpool.Pool
	template string

	drops     sync.WaitGroup
	dropMu    sync.Mutex
	dropFails []string
}

// Clone returns an isolated database carrying the initial schema, with JIT disabled and the
// test DSN's pool bounds. Main must enclose the package's test run so all cleanup is awaited.
// Without LEGION_TEST_PG_DSN the test skips, or fails on GitHub Actions naming ci.yaml's
// daemon-go job (DSN).
func (s *Template) Clone(t testing.TB, prefix string) string {
	t.Helper()
	if s.migrate == nil {
		t.Fatal("enclose the package's test run with testdb.Template.Main or testpg.Main before cloning a database")
	}
	dsn := DSN(t)
	s.once.Do(func() { s.err = s.prepare(dsn) })
	if s.err != nil {
		t.Fatal(s.err)
	}
	name, err := RandomName(prefix)
	if err != nil {
		t.Fatal(err)
	}
	clone, err := DatabaseURL(s.server, name)
	if err != nil {
		t.Fatal(err)
	}
	if clone, err = PoolBounded(s.server, clone); err != nil {
		t.Fatal(err)
	}
	if _, err := s.admin.Exec(context.Background(), "create database "+name+" template "+s.template+" strategy file_copy"); err != nil {
		t.Fatalf("clone %s from the template: %v", name, err)
	}
	t.Cleanup(func() { s.dropInBackground(name) })
	if _, err := s.admin.Exec(context.Background(), WithoutJIT(name)); err != nil {
		t.Fatalf("turn JIT off on the clone %s: %v", name, err)
	}
	return clone
}

// Main runs the tests, waits for their clone drops, then drops the initial schema. A failed
// drop makes a passing run fail instead of leaving a database behind silently, and prints a line
// that starts with `TestMain check failed: `, which keeps a merge group's retry
// (.github/scripts/go-test.sh) from rerunning a failed test alone.
//
// migrate builds the initial schema. It runs once, lazily at the first Clone, and never when no
// test clones. It gets a URL of the new database that carries the test DSN's pool bounds, and it
// must close every pool it opens before it returns: Postgres does not copy a database that has a
// connection.
func (s *Template) Main(prefix string, migrate func(context.Context, string) error, run func() int) int {
	s.prefix, s.migrate = prefix, migrate
	s.dropSlots = make(chan struct{}, templateAdminConns/2)
	code := run()
	if s.admin == nil {
		return code
	}
	defer s.admin.Close()
	s.drops.Wait()
	for _, failure := range s.dropFails {
		fmt.Fprintf(os.Stderr, "testdb: %s\n", failure)
		if code == 0 {
			code = 1
		}
	}
	if len(s.dropFails) > 0 {
		fmt.Fprintf(os.Stderr, "TestMain check failed: testdb: %d of the tests' clone drops failed\n", len(s.dropFails))
	}
	if s.template == "" {
		return code
	}
	ctx, cancel := templateTeardownContext()
	defer cancel()
	if err := Drop(ctx, s.admin, s.template); err != nil {
		fmt.Fprintf(os.Stderr, "testdb: drop the template database %s: %v\n", s.template, err)
		fmt.Fprintln(os.Stderr, "TestMain check failed: testdb: the template database's drop failed")
		if code == 0 {
			code = 1
		}
	}
	return code
}

// templateAdminConns is the size of each Template's admin pool. At most half of those connections
// drop databases at once (dropSlots), leaving connections for clones. A forced drop waits for a
// checkpoint, so letting drops occupy every connection would move that wait back onto the next
// test's clock.
const templateAdminConns = 4

func (s *Template) dropInBackground(name string) {
	s.drops.Go(func() {
		s.dropSlots <- struct{}{}
		defer func() { <-s.dropSlots }()
		ctx, cancel := templateTeardownContext()
		defer cancel()
		if err := Drop(ctx, s.admin, name); err != nil {
			s.dropMu.Lock()
			s.dropFails = append(s.dropFails, fmt.Sprintf("drop the cloned database %s: %v", name, err))
			s.dropMu.Unlock()
		}
	})
}

func templateTeardownContext() (context.Context, context.CancelFunc) {
	return context.WithDeadline(context.Background(), testwait.TeardownDeadline())
}

func (s *Template) prepare(dsn string) error {
	s.server = dsn
	config, err := templateAdminConfig(dsn)
	if err != nil {
		return err
	}
	ctx := context.Background()
	admin, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("open the admin pool: %w", err)
	}
	s.admin = admin
	started := time.Now()
	name, err := RandomName(s.prefix + "_template")
	if err != nil {
		return err
	}
	templateURL, err := DatabaseURL(dsn, name)
	if err != nil {
		return err
	}
	if templateURL, err = PoolBounded(dsn, templateURL); err != nil {
		return err
	}
	if _, err := admin.Exec(ctx, "create database "+name+" strategy file_copy"); err != nil {
		return fmt.Errorf("create the template database: %w", err)
	}
	s.template = name
	if _, err := admin.Exec(ctx, WithoutJIT(name)); err != nil {
		return fmt.Errorf("turn JIT off on the template database: %w", err)
	}
	if err := s.migrate(ctx, templateURL); err != nil {
		return fmt.Errorf("migrate the template database: %w", err)
	}
	fmt.Fprintf(os.Stderr, "testdb: migrated template %s in %s\n", s.prefix, time.Since(started).Round(time.Millisecond))
	// Refuse every later connection, so no session holds the template when a test clones it.
	if _, err := admin.Exec(ctx, "alter database "+name+" with allow_connections false"); err != nil {
		return fmt.Errorf("close the template database to connections: %w", err)
	}
	return nil
}

func templateAdminConfig(dsn string) (*pgxpool.Config, error) {
	adminURL, err := DatabaseURL(dsn, "postgres")
	if err != nil {
		return nil, err
	}
	config, err := pgxpool.ParseConfig(adminURL)
	if err != nil {
		return nil, fmt.Errorf("parse the admin database URL: %w", err)
	}
	config.MaxConns = templateAdminConns
	return config, nil
}
