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

// Template migrates one database and gives every test a separate file-copy clone. The caller
// supplies the migration because this package must not import internal/store: the store's own
// tests import this package, so that import would be a cycle.
// A file copy avoids writing the schema into WAL for every test; asynchronous drops share
// checkpoints without making the next test wait behind all of its predecessors' drops.
// With its stock on (KeepReady), it also makes clones before the tests ask for them, so a test
// takes one rather than wait for its create and the checkpoints the create waits for.
type Template struct {
	prefix    string
	migrate   func(context.Context, string) error
	dropSlots chan struct{}

	once     sync.Once
	err      error
	server   string
	admin    *pgxpool.Pool
	template string

	drops    sync.WaitGroup
	failMu   sync.Mutex
	failures []string

	// keep is how many clones of each prefix the stock holds ready, 0 (no stock) unless
	// KeepReady set it. stocks and asked are stockMu's, and so is the close of stop, Main's word
	// to the producer that the run is over; wake tells the producer that the stock changed.
	keep     int
	stockMu  sync.Mutex
	stocks   map[string][]string // each prefix asked for, with its ready clones, oldest first
	asked    []string            // the prefixes, in the order first asked for
	stop     chan struct{}
	wake     chan struct{}
	producer sync.WaitGroup

	// The producer's test hooks, nil but in this package's tests: aheadCreated runs between a
	// clone's create and its WithoutJIT, on the admin connection the producer holds, and an error
	// it returns stands for a failure there; aheadStocked runs once a clone is in the stock.
	aheadCreated func(name string) error
	aheadStocked func(name string)
}

// KeepReady turns the stock on with k clones of each prefix. A prefix's first Clone makes its
// clone inline; from then on the Template's one producer makes clones of that prefix in the
// background, one at a time, until the stock holds k of them, ready and in flight together, and a
// later Clone of the prefix takes the oldest ready one rather than make its own. A package's
// TestMain turns it on before Main (testpg.MainWithStock), k being its tests' parallelism, so each
// test running at once can find one; without it, the default, every clone is made inline.
func (s *Template) KeepReady(k int) {
	s.keep, s.stocks = k, map[string][]string{}
	s.stop, s.wake = make(chan struct{}), make(chan struct{}, 1)
}

// Clone returns an isolated database carrying the initial schema, with JIT disabled and the
// test DSN's pool bounds, named <prefix>_<random>. Main must enclose the package's test run so all
// cleanup is awaited. The clone and the turn of JIT off are timed as one create span of t's
// (testdbcost). With the stock on, a Clone whose prefix has a clone ready takes it instead, timed
// as a take span of t's, and owns it from then on: its drop is registered as an inline clone's is.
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
	if name, taken := s.take(t, prefix); taken {
		t.Cleanup(func() { s.dropInBackground(name) })
		return s.cloneURL(t, name)
	}
	name, err := RandomName(prefix)
	if err != nil {
		t.Fatal(err)
	}
	clone := s.cloneURL(t, name)
	span := testdbcost.Start(t, "create", "testdb.Template", testdbcost.String("database", "test"),
		testdbcost.String("from", "template"), testdbcost.DB(name))
	if _, err := s.admin.Exec(context.Background(), "create database "+name+" template "+s.template+" strategy file_copy"); err != nil {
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

// cloneURL is the URL of the clone name on the template's server, with the test DSN's pool bounds.
func (s *Template) cloneURL(t testing.TB, name string) string {
	t.Helper()
	clone, err := DatabaseURL(s.server, name)
	if err != nil {
		t.Fatal(err)
	}
	if clone, err = PoolBounded(s.server, clone); err != nil {
		t.Fatal(err)
	}
	return clone
}

// take hands t the oldest clone of prefix the stock holds ready, timed as a take span of t's from
// its ask until it holds the clone, and wakes the producer to make the next. It answers false, and
// records nothing, with the stock off or no clone of prefix ready. A prefix's first ask finds none
// and puts the prefix in the stock, starting the producer at the Template's first such ask.
func (s *Template) take(t testing.TB, prefix string) (string, bool) {
	if s.keep == 0 {
		return "", false
	}
	span := testdbcost.Start(t, "take", "testdb.Template", testdbcost.String("database", "test"))
	s.stockMu.Lock()
	ready, asked := s.stocks[prefix]
	if !asked {
		if len(s.asked) == 0 {
			s.producer.Go(s.produce)
		}
		s.asked = append(s.asked, prefix)
	}
	var name string
	if len(ready) > 0 {
		name, ready = ready[0], ready[1:]
	}
	s.stocks[prefix] = ready
	s.stockMu.Unlock()
	if !asked || name != "" {
		s.wakeProducer()
	}
	if name == "" {
		return "", false
	}
	span.Set(testdbcost.DB(name))
	span.End(nil)
	return name, true
}

// wakeProducer tells the producer that the stock changed, without waiting for it: one wake
// pending is enough, since the producer reads the whole stock each time it wakes.
func (s *Template) wakeProducer() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// produce is the stock's one producer. It makes a clone of the prefix wanted names, one at a time,
// and puts it in the stock once it is whole, until Main stops it: it starts no create once
// stopped, and the one in flight then ends first, in the stock or dropped. Its first failure ends
// it, as a failure of the run (Main), and the tests then make every clone inline.
func (s *Template) produce() {
	for {
		s.stockMu.Lock()
		prefix, stopped := s.wanted(), s.stopped()
		s.stockMu.Unlock()
		if stopped {
			return
		}
		if prefix == "" {
			select {
			case <-s.wake:
			case <-s.stop:
			}
			continue
		}
		name, err := s.makeAhead(prefix)
		if err != nil {
			s.fail(err.Error())
			return
		}
		s.stockMu.Lock()
		s.stocks[prefix] = append(s.stocks[prefix], name)
		s.stockMu.Unlock()
		if s.aheadStocked != nil {
			s.aheadStocked(name)
		}
	}
}

// stopped is whether Main has stopped the stock. The caller holds stockMu, under which Main closes
// stop, so a producer that reads it open starts its next create before the stop, which waits for it.
func (s *Template) stopped() bool {
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

// wanted is the prefix whose clone the producer makes next: of those holding the fewest ready
// clones, the first asked for, when it holds fewer than keep, else "". The caller holds stockMu.
// The one producer starts a clone only here, so ready and in flight together never pass keep.
func (s *Template) wanted() string {
	next, fewest := "", s.keep
	for _, prefix := range s.asked {
		if ready := len(s.stocks[prefix]); ready < fewest {
			next, fewest = prefix, ready
		}
	}
	return next
}

// makeAhead makes a clone of prefix before a test asks for it, on one admin connection it holds
// from the create to the turn of JIT off: the producer's one connection of the admin pool. It is
// the producer's from its create until it is whole; a failure after the create drops it through
// the background drop. The create and the turn of JIT off are timed as one create span of no
// test's, marked background since no test waits for it; the test that takes it records a take.
func (s *Template) makeAhead(prefix string) (string, error) {
	name, err := RandomName(prefix)
	if err != nil {
		return "", err
	}
	ctx, cancel := templateTeardownContext()
	defer cancel()
	span := testdbcost.Start(nil, "create", "testdb.Template", testdbcost.String("database", "test"),
		testdbcost.String("from", "template"), testdbcost.DB(name), testdbcost.Bool("background", true))
	conn, err := s.admin.Acquire(ctx)
	if err != nil {
		span.End(err)
		return "", fmt.Errorf("take an admin connection to clone %s ahead of its test: %w", name, err)
	}
	if _, err := conn.Exec(ctx, "create database "+name+" template "+s.template+" strategy file_copy"); err != nil {
		conn.Release()
		span.End(err)
		return "", fmt.Errorf("clone %s from the template ahead of its test: %w", name, err)
	}
	if s.aheadCreated != nil {
		err = s.aheadCreated(name)
	}
	if err == nil {
		_, err = conn.Exec(ctx, WithoutJIT(name))
	}
	conn.Release()
	span.End(err)
	if err != nil {
		s.dropInBackground(name)
		return "", fmt.Errorf("turn JIT off on the clone %s made ahead of its test: %w", name, err)
	}
	return name, nil
}

// stopStock stops the producer, waits for its create in flight, and drops each clone left in the
// stock, once, through the drop slots: no test took it, so it is still the Template's.
func (s *Template) stopStock() {
	if s.stop == nil {
		return
	}
	s.stockMu.Lock()
	close(s.stop)
	s.stockMu.Unlock()
	s.producer.Wait()
	s.stockMu.Lock()
	defer s.stockMu.Unlock()
	for _, prefix := range s.asked {
		for _, name := range s.stocks[prefix] {
			s.dropInBackground(name)
		}
		s.stocks[prefix] = nil
	}
}

// fail records a failure of work no test owns, a background drop's or the producer's, which Main
// reports and which fails a passing run.
func (s *Template) fail(failure string) {
	s.failMu.Lock()
	s.failures = append(s.failures, failure)
	s.failMu.Unlock()
}

// Main runs the tests, stops the stock's producer and drops each clone left in the stock, waits
// for every clone drop, then drops the initial schema. A failed drop, or a failure of the
// producer, makes a passing run fail instead of leaving a database behind silently.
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
	s.stopStock()
	s.drops.Wait()
	for _, failure := range s.failures {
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
// drop databases at once (dropSlots), and the stock's one producer holds at most one more,
// leaving a connection for an inline clone. A forced drop waits for a checkpoint, so letting
// drops occupy every connection would move that wait back onto the next test's clock.
const templateAdminConns = 4

// dropInBackground drops the clone name once its test has returned, or once the stock gave it up,
// in a goroutine Main waits for, holding one of the drop slots, and timed as a drop span of no
// test's, marked background since no test waits for it (dropDatabase).
func (s *Template) dropInBackground(name string) {
	s.drops.Go(func() {
		s.dropSlots <- struct{}{}
		defer func() { <-s.dropSlots }()
		ctx, cancel := templateTeardownContext()
		defer cancel()
		if err := dropDatabase(ctx, nil, s.admin, name, "testdb.Template", testdbcost.String("database", "test"),
			testdbcost.Bool("background", true)); err != nil {
			s.fail(fmt.Sprintf("drop the cloned database %s: %v", name, err))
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
		testdbcost.String("from", "empty"))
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
	if _, err := admin.Exec(ctx, "create database "+name+" strategy file_copy"); err != nil {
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
