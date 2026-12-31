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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/testservicetiming"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type Template struct {
	prefix    string
	migrate   func(context.Context, string) error
	dropSlots chan struct{}

	once     sync.Once
	err      error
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

type spareClone struct {
	name string
	err  error
}

const spareMakers = templateAdminConns / 2

func (s *Template) Clone(t testing.TB, prefix string) string {
	t.Helper()
	return s.clone(t, t, prefix, "")
}

// PreparedName returns the immutable database that Main drops after the run.
func (s *Template) PreparedName(t testing.TB) string {
	t.Helper()
	s.prepareFor(t, "")
	return s.template
}

// ClonePrepared clones a database owned by another process on the same test server.
func (s *Template) ClonePrepared(t testing.TB, prefix, name string) string {
	t.Helper()
	if name == "" {
		t.Fatal("testdb: no prepared template name")
	}
	return s.clone(t, t, prefix, name)
}

// SeededCloner prepares an immutable fixture and drops it with owner.
func (s *Template) SeededCloner(t, owner testing.TB, prefix string, seed func(string)) func(testing.TB) string {
	t.Helper()
	dsn := s.clone(t, owner, prefix, "")
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	seed(dsn)
	source := pgx.Identifier{config.ConnConfig.Database}.Sanitize()
	if _, err := s.admin.Exec(t.Context(), "alter database "+source+" with allow_connections false"); err != nil {
		t.Fatalf("close the seeded template to connections: %v", err)
	}
	return func(child testing.TB) string {
		child.Helper()
		name, err := s.newCloneFrom(prefix, source)
		return s.cloneDSN(child, child, name, err)
	}
}

func (s *Template) prepareFor(t testing.TB, borrowed string) {
	t.Helper()
	if s.migrate == nil {
		t.Fatal("enclose the package's test run with testdb.Template.Main or testpg.Main before cloning a database")
	}
	dsn := ServerDSN(t)
	s.once.Do(func() {
		s.borrowed = borrowed
		s.err = s.prepare(dsn)
	})
	if s.borrowed != borrowed {
		t.Fatal("testdb: the test process cannot change its template")
	}
	if s.err != nil {
		t.Fatal(s.err)
	}
}

func (s *Template) clone(t, owner testing.TB, prefix, borrowed string) string {
	t.Helper()
	s.prepareFor(t, borrowed)
	var made spareClone
	if borrowed == "" && prefix == s.prefix {
		s.startSpares.Do(func() {
			for range spareMakers {
				s.spares.Go(s.makeSpares)
			}
		})
		select {
		case made = <-s.spare:
		case <-testwait.Context(t).Done():
			t.Fatalf("testdb: no spare maker had made a clone of %s by the end of the wait (testwait.Context)", s.prefix)
		}
	} else {
		made.name, made.err = s.newClone(prefix)
	}
	return s.cloneDSN(t, owner, made.name, made.err)
}

func (s *Template) cloneDSN(t, owner testing.TB, name string, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	owner.Cleanup(func() { s.dropInBackground(name) })
	clone, err := DatabaseURL(s.server, name)
	if err != nil {
		t.Fatal(err)
	}
	if clone, err = PoolBounded(s.server, clone); err != nil {
		t.Fatal(err)
	}
	return clone
}

func (s *Template) newClone(prefix string) (string, error) {
	source := s.template
	if s.borrowed != "" {
		source = pgx.Identifier{s.borrowed}.Sanitize()
	}
	return s.newCloneFrom(prefix, source)
}

func (s *Template) newCloneFrom(prefix, source string) (string, error) {
	name, err := RandomName(prefix)
	if err != nil {
		return "", err
	}
	ctx := context.Background()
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
	s.prefix, s.migrate = prefix, migrate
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
			return fmt.Errorf("read prepared template %s: %w", s.borrowed, err)
		}
		if !immutable {
			return fmt.Errorf("prepared template %s still allows connections", s.borrowed)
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
