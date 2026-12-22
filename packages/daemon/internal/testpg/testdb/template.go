package testdb

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/testservicetiming"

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

	spare      chan spareClone
	stopSpares chan struct{}
	spares     sync.WaitGroup

	drops     sync.WaitGroup
	dropMu    sync.Mutex
	dropFails []string
}

// spareClone is a clone a spare maker made ahead of the test that takes it, or why it made none.
type spareClone struct {
	name string
	err  error
}

// spareMakers is how many clones of Main's prefix a Template makes ahead of the tests that ask for
// them, each on an admin connection that no drop holds (dropSlots). A clone copies the template's
// files between two checkpoints, which a test would otherwise wait for at its start.
const spareMakers = templateAdminConns / 2

// Clone returns an isolated database carrying the initial schema, with JIT disabled, generic plans
// (GenericPlans) and the test DSN's pool bounds. A clone of Main's prefix is one the spare makers
// made ahead of the test (makeSpares). Main must enclose the package's test run so all cleanup is
// awaited.
func (s *Template) Clone(t testing.TB, prefix string) string {
	t.Helper()
	if s.migrate == nil {
		t.Fatal("enclose the package's test run with testdb.Template.Main or testpg.Main before cloning a database")
	}
	dsn := ServerDSN(t)
	s.once.Do(func() {
		if s.err = s.prepare(dsn); s.err == nil {
			for range spareMakers {
				s.spares.Go(s.makeSpares)
			}
		}
	})
	if s.err != nil {
		t.Fatal(s.err)
	}
	var made spareClone
	if prefix == s.prefix {
		select {
		case made = <-s.spare:
		case <-testwait.Context(t).Done():
			t.Fatalf("testdb: no spare maker had made a clone of %s by the end of the wait (testwait.Context)", s.prefix)
		}
	} else {
		made.name, made.err = s.newClone(prefix)
	}
	if made.err != nil {
		t.Fatal(made.err)
	}
	t.Cleanup(func() { s.dropInBackground(made.name) })
	clone, err := DatabaseURL(s.server, made.name)
	if err != nil {
		t.Fatal(err)
	}
	if clone, err = PoolBounded(s.server, clone); err != nil {
		t.Fatal(err)
	}
	return clone
}

// newClone makes a clone of the template named after prefix, with JIT off and generic plans.
func (s *Template) newClone(prefix string) (string, error) {
	name, err := RandomName(prefix)
	if err != nil {
		return "", err
	}
	ctx := context.Background()
	if _, err := s.admin.Exec(ctx, "create database "+name+" template "+s.template+" strategy file_copy"); err != nil {
		return "", fmt.Errorf("clone %s from the template: %w", name, err)
	}
	if _, err := s.admin.Exec(ctx, WithoutJIT(name)); err != nil {
		s.dropInBackground(name)
		return "", fmt.Errorf("turn JIT off on the clone %s: %w", name, err)
	}
	if _, err := s.admin.Exec(ctx, GenericPlans(name)); err != nil {
		s.dropInBackground(name)
		return "", fmt.Errorf("plan generically on the clone %s: %w", name, err)
	}
	return name, nil
}

// makeSpares makes clones of Main's prefix one after another and hands each to the next Clone of
// that prefix, until Main's run ends; it drops the clone it holds then.
func (s *Template) makeSpares() {
	for {
		var made spareClone
		made.name, made.err = s.newClone(s.prefix)
		select {
		case s.spare <- made:
		case <-s.stopSpares:
			if made.err == nil {
				s.dropInBackground(made.name)
			}
			return
		}
	}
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
	s.spare, s.stopSpares = make(chan spareClone), make(chan struct{})
	code := run()
	close(s.stopSpares)
	// After run Go's alarm no longer runs, so the makers' wait has a bound of its own. A maker still
	// in its clone's create database holds an admin connection, which the pool's Close would wait
	// for: Main then ends here, leaving the template database behind.
	if !returnsBy(s.spares.Wait, testwait.TeardownDeadline()) {
		fmt.Fprintf(os.Stderr, "testdb: the spare makers of %s had not ended by the teardown deadline (testwait.TeardownDeadline): a clone's create database still runs\n", s.prefix)
		return max(code, 1)
	}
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
	if err := Drop(ctx, s.admin, s.template); err != nil {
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

// returnsBy reports whether wait returns before end. A wait still running at end goes on, on a
// goroutine of its own.
func returnsBy(wait func(), end time.Time) bool {
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		wait()
	}()
	bound := time.NewTimer(time.Until(end))
	defer bound.Stop()
	select {
	case <-returned:
		return true
	case <-bound.C:
		return false
	}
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
	took := time.Since(started)
	fmt.Fprintf(os.Stderr, "testdb: migrated template %s in %s\n", s.prefix, took.Round(time.Millisecond))
	server := ""
	if config.ConnConfig.Host != "" {
		server = net.JoinHostPort(config.ConnConfig.Host, strconv.FormatUint(uint64(config.ConnConfig.Port), 10))
	}
	if err := testservicetiming.Template(took, server); err != nil {
		return err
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
