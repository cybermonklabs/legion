package testdb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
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

	// createPID/createStarted identify the creating session if CREATE's result was uncertain.
	// Teardown waits for that exact session to exit before dropping the name: a cancelled client
	// does not prove that the server has stopped creating its database.
	createPID     uint32
	createStarted time.Time

	drops     sync.WaitGroup
	dropMu    sync.Mutex
	dropFails []string
}

// Clone returns an isolated database carrying the initial schema, with JIT disabled and the
// test DSN's pool bounds. Main must enclose the package's test run so all cleanup is awaited.
func (s *Template) Clone(t testing.TB, prefix string) string {
	t.Helper()
	if s.migrate == nil {
		t.Fatal("enclose the package's test run with testdb.Template.Main or testpg.Main before cloning a database")
	}
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip(SkipMessage)
	}
	s.once.Do(func() { s.err = s.prepare(context.Background(), dsn) })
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

// Prepare builds the initial schema on dsn's server now rather than at the first Clone, so the
// migration can run beside the tests while a TestMain goes on into m.Run: a caller runs it on a
// goroutine of its own. Every step it takes, the migration included, runs on ctx and ends when ctx
// does. It prepares the template once, as Clone does: a Clone that comes while it runs waits for it
// and gets its answer, and a Prepare that ctx ended leaves the template unusable, so a caller ends
// ctx only once no test will clone again, and waits for Prepare to return before Main's teardown.
// Main must enclose the call, as it encloses a Clone.
func (s *Template) Prepare(ctx context.Context, dsn string) error {
	if s.migrate == nil {
		return errors.New("enclose the package's test run with testdb.Template.Main or testpg.Main before preparing its template")
	}
	s.once.Do(func() { s.err = s.prepare(ctx, dsn) })
	return s.err
}

// Main runs the tests, waits for their clone drops, then drops the initial schema. A failed
// drop makes a passing run fail instead of leaving a database behind silently. If a cancelled
// preparation lost CREATE's answer, teardown waits for its creating session to exit before
// dropping the recorded name, which may not exist if CREATE never ran.
//
// migrate builds the initial schema. It runs once, at the first Clone or at Prepare, whichever
// comes first, and never when neither does. It gets the preparation's context (Prepare's, or no
// deadline under a Clone) and a URL of the new database carrying the test DSN's pool bounds. It
// must close every pool it opens before it returns: Postgres does not copy a database that has
// a connection.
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
	if err := s.dropTemplate(ctx); err != nil {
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

// dropTemplate waits for an uncertain CREATE's session to finish before dropping its name. A
// missing database is success only on that path: the cancelled command may never have run.
func (s *Template) dropTemplate(ctx context.Context) error {
	if s.createPID != 0 {
		for {
			var creating bool
			if err := s.admin.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
				where pid = $1 and backend_start = $2)`, int64(s.createPID), s.createStarted).Scan(&creating); err != nil {
				return fmt.Errorf("wait for the template's creating session to exit: %w", err)
			}
			if !creating {
				break
			}
			timer := time.NewTimer(250 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("wait for the template's creating session to exit: %w", ctx.Err())
			case <-timer.C:
			}
		}
	}
	err := Drop(ctx, s.admin, s.template)
	var pgErr *pgconn.PgError
	if s.createPID != 0 && errors.As(err, &pgErr) && pgErr.Code == "3D000" {
		return nil
	}
	return err
}

// prepare creates the template on dsn's server and migrates it, each step on ctx.
func (s *Template) prepare(ctx context.Context, dsn string) error {
	s.server = dsn
	config, err := templateAdminConfig(dsn)
	if err != nil {
		return err
	}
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
	creator, err := admin.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire the template's creating connection: %w", err)
	}
	defer creator.Release()
	var backendStarted time.Time
	if err := creator.QueryRow(ctx, `select backend_start from pg_stat_activity
		where pid = pg_backend_pid()`).Scan(&backendStarted); err != nil {
		return fmt.Errorf("identify the template's creating session: %w", err)
	}
	s.template = name
	if _, err := creator.Exec(ctx, "create database "+name+" strategy file_copy"); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42P04" {
			// A name collision is not ownership of the database that was already there.
			s.template = ""
		}
		s.createPID, s.createStarted = creator.Conn().PgConn().PID(), backendStarted
		// Never return this session to the pool: teardown must observe its exit before DROP.
		// Close the socket as well if pgx has already begun its asynchronous error cleanup.
		_ = creator.Conn().PgConn().Conn().Close()
		_ = creator.Conn().Close(ctx)
		return fmt.Errorf("create the template database: %w", err)
	}
	creator.Release()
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
