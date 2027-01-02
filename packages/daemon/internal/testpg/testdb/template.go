package testdb

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/testservicetiming"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type Template struct {
	prefix    string
	steps     Steps
	dropSlots chan struct{}

	once     sync.Once
	err      error
	asked    string
	server   string
	admin    *pgxpool.Pool
	template string
	borrowed string

	spare       chan spareClone
	startSpares sync.Once
	stopSpares  chan struct{}
	spares      sync.WaitGroup

	drops     sync.WaitGroup
	dropMu    sync.Mutex
	dropFails []string
}

// Steps are what a package's template takes.
type Steps struct {
	// Migrate makes the template's form in the empty database at the URL it is given.
	Migrate func(context.Context, string) error
	// Load reads what this process needs from a database of the template's form. Main's process
	// runs it once, before its first clone: on the template after Migrate or, where it borrows a
	// template it did not make, which refuses connections, on a clone of it that it then drops. Nil
	// for none.
	Load func(context.Context, string) error
	// Snapshot is the name of the template that a Bazel snapshot of the test's server holds
	// (BuildSnapshot), which the process borrows in place of making one where BazelTemplateEnv is 1.
	// Empty for none.
	Snapshot string
}

// BazelTemplateEnv is 1 where the test's PostgreSQL server came from a Bazel snapshot that holds
// each Steps.Snapshot template (bazel/postgres/BUILD.bazel, the postgres_dispatch_daemon service of
// bazel/go/services.bzl).
const BazelTemplateEnv = "LEGION_TEST_BAZEL_TEMPLATE"

type spareClone struct {
	name string
	err  error
}

const spareMakers = templateAdminConns / 2

func (s *Template) Clone(t testing.TB, prefix string) string {
	t.Helper()
	return s.clone(t, prefix, "")
}

// PreparedName returns the immutable database this process clones: the one Main drops after the run,
// or the one it borrows (a Bazel snapshot's, or another process's).
func (s *Template) PreparedName(t testing.TB) string {
	t.Helper()
	s.prepareFor(t, "")
	return cmp.Or(s.template, s.borrowed)
}

// ClonePrepared clones a database owned by another process on the same test server.
func (s *Template) ClonePrepared(t testing.TB, prefix, name string) string {
	t.Helper()
	if name == "" {
		t.Fatal("testdb: no prepared template name")
	}
	return s.clone(t, prefix, name)
}

func (s *Template) prepareFor(t testing.TB, borrowed string) {
	t.Helper()
	if s.steps.Migrate == nil {
		t.Fatal("enclose the package's test run with testdb.Template.Main or testpg.Main before cloning a database")
	}
	dsn := ServerDSN(t)
	s.once.Do(func() {
		s.asked, s.borrowed = borrowed, borrowed
		if borrowed == "" && s.steps.Snapshot != "" && os.Getenv(BazelTemplateEnv) == "1" {
			s.borrowed = s.steps.Snapshot
		}
		s.err = s.prepare(dsn)
	})
	if s.asked != borrowed {
		t.Fatal("testdb: the test process cannot change its template")
	}
	if s.err != nil {
		t.Fatal(s.err)
	}
}

func (s *Template) clone(t testing.TB, prefix, borrowed string) string {
	t.Helper()
	s.prepareFor(t, borrowed)
	var made spareClone
	if borrowed == "" && prefix == s.prefix {
		s.startSpares.Do(func() {
			for range spareMakers {
				s.spares.Go(s.makeSpares)
			}
		})
		began := time.Now()
		wait := testwait.Context(t)
		select {
		case made = <-s.spare:
		case <-wait.Done():
			waited := time.Since(began).Round(time.Millisecond)
			if margin, atDeadline := testwait.AtDeadline(wait); atDeadline {
				t.Fatalf("testdb: the wait for a clone of %s ended after %s, at the test binary's deadline less %s (testwait.Margin)", s.prefix, waited, margin)
			}
			t.Fatalf("testdb: no spare maker had made a clone of %s after %s, the end of the wait's own span (testwait.Context)", s.prefix, waited)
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

func (s *Template) newClone(prefix string) (string, error) {
	name, err := RandomName(prefix)
	if err != nil {
		return "", err
	}
	ctx := context.Background()
	source := s.template
	if s.borrowed != "" {
		source = pgx.Identifier{s.borrowed}.Sanitize()
	}
	if _, err := s.admin.Exec(ctx, "create database "+name+" template "+source+" strategy file_copy"); err != nil {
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

func (s *Template) Main(prefix string, migrate func(context.Context, string) error, run func() int) int {
	return s.MainWith(prefix, Steps{Migrate: migrate}, run)
}

// MainWith runs run with the template that steps make, and drops what the run cloned.
func (s *Template) MainWith(prefix string, steps Steps, run func() int) int {
	s.prefix, s.steps = prefix, steps
	s.dropSlots = make(chan struct{}, templateAdminConns/2)
	s.spare, s.stopSpares = make(chan spareClone), make(chan struct{})
	code := run()
	close(s.stopSpares)
	if !returnsBy(s.spares.Wait, testwait.TeardownDeadline()) {
		fmt.Fprintf(os.Stderr, "testdb: the spare makers of %s had not ended by the teardown deadline (testwait.TeardownDeadline): a clone is still being made\n", s.prefix)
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
	if s.borrowed != "" {
		var immutable bool
		if err := admin.QueryRow(ctx, "select not datallowconn from pg_database where datname = $1", s.borrowed).Scan(&immutable); err != nil {
			if errors.Is(err, pgx.ErrNoRows) && s.borrowed == s.steps.Snapshot {
				return fmt.Errorf("the server's Bazel snapshot holds no template %s, the one of this binary's migrations (%s is 1)", s.borrowed, BazelTemplateEnv)
			}
			return fmt.Errorf("read prepared template %s: %w", s.borrowed, err)
		}
		if !immutable {
			return fmt.Errorf("prepared template %s still allows connections", s.borrowed)
		}
		if s.steps.Load != nil {
			if err := s.loadFromClone(ctx); err != nil {
				return err
			}
		}
		if s.borrowed == s.steps.Snapshot {
			fmt.Fprintf(os.Stderr, "testdb: %s clones %s, the template of the server's Bazel snapshot, and migrates none\n", s.prefix, s.borrowed)
		}
		return nil
	}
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
	server := ""
	if config.ConnConfig.Host != "" {
		server = net.JoinHostPort(config.ConnConfig.Host, strconv.FormatUint(uint64(config.ConnConfig.Port), 10))
	}
	return migrateTemplate(ctx, admin, s.prefix, name, templateURL, server, s.steps, started)
}

// loadFromClone runs Steps.Load on a clone of the borrowed template, and drops the clone.
func (s *Template) loadFromClone(ctx context.Context) error {
	name, err := s.newClone(s.prefix + "_load")
	if err != nil {
		return err
	}
	defer s.dropInBackground(name)
	clone, err := DatabaseURL(s.server, name)
	if err != nil {
		return err
	}
	if clone, err = PoolBounded(s.server, clone); err != nil {
		return err
	}
	if err := s.steps.Load(ctx, clone); err != nil {
		return fmt.Errorf("load from %s, a clone of the borrowed template %s: %w", name, s.borrowed, err)
	}
	return nil
}

// migrateTemplate turns JIT off on name, a new database at templateURL, gives it the form of steps,
// and closes it to connections.
func migrateTemplate(ctx context.Context, admin Execer, prefix, name, templateURL, server string, steps Steps, started time.Time) error {
	if _, err := admin.Exec(ctx, WithoutJIT(name)); err != nil {
		return fmt.Errorf("turn JIT off on the template database: %w", err)
	}
	if err := steps.Migrate(ctx, templateURL); err != nil {
		return fmt.Errorf("migrate the template database: %w", err)
	}
	if steps.Load != nil {
		if err := steps.Load(ctx, templateURL); err != nil {
			return fmt.Errorf("load from the template database: %w", err)
		}
	}
	took := time.Since(started)
	fmt.Fprintf(os.Stderr, "testdb: migrated template %s in %s\n", prefix, took.Round(time.Millisecond))
	if err := testservicetiming.Template(took, server); err != nil {
		return err
	}
	if _, err := admin.Exec(ctx, "alter database "+name+" with allow_connections false"); err != nil {
		return fmt.Errorf("close the template database to connections: %w", err)
	}
	return nil
}

// BuildSnapshot makes the template name with migrate on the PostgreSQL server that listens in
// socketDir: the server of a Bazel snapshot action (bazel/postgres/pg_snapshot.sh). A test process
// on a server restored from the snapshot borrows it where its Steps.Snapshot is name. Like the
// package's other database names, name goes into SQL as it is, so it is lower case.
func BuildSnapshot(socketDir, name string, migrate func(context.Context, string) error) error {
	at := func(database string) string {
		return (&url.URL{Scheme: "postgres", User: url.User("postgres"), Path: "/" + database,
			RawQuery: url.Values{"host": {socketDir}, "sslmode": {"disable"}}.Encode()}).String()
	}
	ctx := context.Background()
	started := time.Now()
	admin, err := pgx.Connect(ctx, at("postgres"))
	if err != nil {
		return fmt.Errorf("connect to the snapshot server: %w", err)
	}
	defer func() { _ = admin.Close(ctx) }()
	if _, err := admin.Exec(ctx, "create database "+name+" strategy file_copy"); err != nil {
		return fmt.Errorf("create the template database %s: %w", name, err)
	}
	return migrateTemplate(ctx, admin, name, name, at(name), "", Steps{Migrate: migrate}, started)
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
