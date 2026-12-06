package testdb

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Template migrates one database and gives every test a separate clone of it. The caller
// supplies the migration because this package must not import internal/store: the store's own
// tests import this package, so that import would be a cycle.
// On this branch, the measured WAL_LOG trial of INFRA-7830, a clone is copied through the
// write-ahead log (strategy wal_log), where main's file copy avoids writing the schema into WAL
// for every test; the trial measures that choice again. Asynchronous drops share checkpoints
// without making the next test wait behind all of its predecessors' drops.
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
// The clone and the turn of JIT off are timed as one create span of t's (testdbcost).
func (s *Template) Clone(t testing.TB, prefix string) string {
	t.Helper()
	if s.migrate == nil {
		t.Fatal("enclose the package's test run with testdb.Template.Main or testpg.Main before cloning a database")
	}
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip(SkipMessage)
	}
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
	span := testdbcost.Start(t, "create", "testdb.Template", testdbcost.String("database", "test"),
		testdbcost.String("from", "template"), testdbcost.String("strategy", "wal_log"), testdbcost.DB(name))
	if _, err := s.admin.Exec(context.Background(), "create database "+name+" template "+s.template+" strategy wal_log"); err != nil {
		span.End(err)
		t.Fatalf("clone %s from the template: %v", name, err)
	}
	t.Cleanup(func() { s.dropInBackground(name) })
	_, err = s.admin.Exec(context.Background(), WithoutJIT(name))
	span.End(err)
	if err != nil {
		t.Fatalf("turn JIT off on the clone %s: %v", name, err)
	}
	return clone
}

// Main runs the tests, waits for their clone drops, then drops the initial schema. A failed
// drop makes a passing run fail instead of leaving a database behind silently.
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
	if s.template == "" {
		return code
	}
	ctx, cancel := templateTeardownContext()
	defer cancel()
	if err := dropDatabase(ctx, nil, s.admin, s.template, "testdb.Template", testdbcost.String("database", "template")); err != nil {
		fmt.Fprintf(os.Stderr, "testdb: drop the template database %s: %v\n", s.template, err)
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

// dropInBackground drops the clone name once its test has returned, in a goroutine Main waits
// for, holding one of the drop slots, and timed as a drop span of no test's, marked background
// since no test waits for it (dropDatabase).
func (s *Template) dropInBackground(name string) {
	s.drops.Go(func() {
		s.dropSlots <- struct{}{}
		defer func() { <-s.dropSlots }()
		ctx, cancel := templateTeardownContext()
		defer cancel()
		if err := dropDatabase(ctx, nil, s.admin, name, "testdb.Template", testdbcost.String("database", "test"),
			testdbcost.Bool("background", true)); err != nil {
			s.dropMu.Lock()
			s.dropFails = append(s.dropFails, fmt.Sprintf("drop the cloned database %s: %v", name, err))
			s.dropMu.Unlock()
		}
	})
}

func templateTeardownContext() (context.Context, context.CancelFunc) {
	return context.WithDeadline(context.Background(), testwait.TeardownDeadline())
}

// prepare makes the template: a database of its own on the server dsn names, with JIT off, which
// migrate builds the initial schema in and which is then closed to connections. The making is
// timed as one create span of no test's (testdbcost), from before the admin pool's first
// connection until the template is closed, which names the template's size where the span
// records it (pg_database_size, read only then); the migrate callback is a migrate span of its
// own inside it, and each migration the store applies there a store run of its own.
func (s *Template) prepare(dsn string) (err error) {
	span := testdbcost.Start(nil, "create", "testdb.Template", testdbcost.String("database", "template"),
		testdbcost.String("from", "empty"), testdbcost.String("strategy", "wal_log"))
	defer func() { span.End(err) }()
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
	span.Set(testdbcost.DB(name))
	templateURL, err := DatabaseURL(dsn, name)
	if err != nil {
		return err
	}
	if templateURL, err = PoolBounded(dsn, templateURL); err != nil {
		return err
	}
	if _, err := admin.Exec(ctx, "create database "+name+" strategy wal_log"); err != nil {
		return fmt.Errorf("create the template database: %w", err)
	}
	s.template = name
	if _, err := admin.Exec(ctx, WithoutJIT(name)); err != nil {
		return fmt.Errorf("turn JIT off on the template database: %w", err)
	}
	migration := testdbcost.Start(nil, "migrate", "testdb.Template", testdbcost.DB(name))
	err = s.migrate(ctx, templateURL)
	migration.End(err)
	if err != nil {
		return fmt.Errorf("migrate the template database: %w", err)
	}
	fmt.Fprintf(os.Stderr, "testdb: migrated template %s in %s\n", s.prefix, time.Since(started).Round(time.Millisecond))
	// The size is the span's alone: a read that fails leaves it out and the template as made.
	if span != nil {
		var bytes int64
		if err := admin.QueryRow(ctx, "select pg_database_size($1)", name).Scan(&bytes); err == nil {
			span.Set(testdbcost.Int64("bytes", bytes))
		}
	}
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
