package testbuild

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// dispatchTemplate is the database every Dispatch database a test takes (DispatchDatabase) is a
// file copy of: one database brought to Dispatch's schema once per test process
// (migrateDispatchTemplate), at its first clone, or from the start of the run where the test
// binary's startPlans entry asks (warmDispatchTemplate), whichever reaches the template's once
// first. Main encloses every run in its Main.
var dispatchTemplate testdb.Template

// dispatchPrepared is closed when the preparation of the Dispatch template that Main started
// beside the tests has returned, nil where Main started none (warmDispatchTemplate).
var dispatchPrepared chan struct{}

// DispatchDatabase is a database of t's own on LEGION_TEST_PG_DSN's server, a clone of the Dispatch
// template dropped when t ends, as the plain URL a child process reads: cmd/dispatch's store.Open
// refuses a URL that sets pool_max_conns (plainURL). A Dispatch server started on it finds every
// migration applied. It skips t where LEGION_TEST_PG_DSN is unset.
func DispatchDatabase(t testing.TB) string {
	t.Helper()
	if !shared.main {
		t.Fatal("testbuild.DispatchDatabase needs the package's TestMain to run the package's tests inside testbuild.Main")
	}
	plain, err := plainURL(dispatchTemplate.Clone(t, "dispatch_scratch_test"))
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

// migrateDispatchTemplate brings templateURL to Dispatch's schema with this process's cmd/dispatch.
// Its wait for that build ends with ctx too, so a preparation Main started stops waiting when Main
// ends it.
func migrateDispatchTemplate(ctx context.Context, templateURL string) error {
	binary, err := builtBinaryWithin(ctx, "./cmd/dispatch")
	if err != nil {
		return err
	}
	plain, err := plainURL(templateURL)
	if err != nil {
		return err
	}
	return MigrateDispatchDatabase(ctx, binary, plain)
}

// warmDispatchTemplate prepares the Dispatch template on a goroutine of its own, where
// LEGION_TEST_PG_DSN names a server, and returns at once: it reads that server now, before a serial
// test can change the variable, and waits for no database before the tests run, so a server that
// never answers holds no test back and leaves go test's alarm to bound the run. The preparation
// runs on a context that ends at the test binary's deadline (testwait.BinaryDeadline) or when the
// cleanup it answers ends it; that cleanup then waits for it, before Main drops the template and
// stops the builds.
func warmDispatchTemplate() func() {
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		return func() {}
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if deadline, ok := testwait.BinaryDeadline(); ok {
		ctx, cancel = context.WithDeadline(context.Background(), deadline)
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	done := make(chan struct{})
	dispatchPrepared = done
	go func() {
		defer close(done)
		// A preparation the cleanup ended is the run's end, not a fault of the template.
		if err := dispatchTemplate.Prepare(ctx, dsn); err != nil && !errors.Is(ctx.Err(), context.Canceled) {
			fmt.Fprintf(os.Stderr, "testbuild: prepare the Dispatch template: %v\n", err)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// MigrateDispatchDatabase brings the database plainURL names to Dispatch's schema with
// `<binary> backfill-block-ids`, which opens it as a server's boot does (openMigrated): it runs
// Dispatch's migrations (store.Migrate) and installs the store's block schema
// (schemanodes.InstallFromStore), then finds no document to stamp in a database that holds none,
// and exits 0 with its pool closed, as Postgres requires of a database it copies. The command runs
// in a home of its own, so it reads no envoy.json, and DISPATCH_SERVER_URL names an address that
// nothing serves: the command reads it as the server's origin and calls nothing there. The
// Dispatch template is migrated so; a test that holds a clone to a fresh migration migrates its
// own database with it.
func MigrateDispatchDatabase(ctx context.Context, binary, plainURL string) error {
	home, err := os.MkdirTemp("", "dispatch-migrate-")
	if err != nil {
		return fmt.Errorf("make the home of Dispatch's migration: %w", err)
	}
	defer os.RemoveAll(home)
	command := exec.CommandContext(ctx, binary, "backfill-block-ids")
	command.Dir = home
	command.Env = []string{"HOME=" + home, "DATABASE_URL=" + plainURL, "DISPATCH_SERVER_URL=http://127.0.0.1:1"}
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("migrate Dispatch's database (dispatch backfill-block-ids): %v\n%s", err, output)
	}
	return nil
}

// plainURL is dsn, a URL testdb made for a pgx pool (a Template's clone, or the template itself),
// with every pgxpool key of its query taken out: the URL a child process reads, since
// cmd/dispatch's store.Open refuses one that sets pool_max_conns. testdb.DatabaseURL makes the
// rewrite, with its one list of those keys and its check that pgx reads the rewrite as the same
// server, login and database; neither refusal prints dsn, which holds the login's password.
func plainURL(dsn string) (string, error) {
	config, err := pgconn.ParseConfig(dsn)
	if err != nil {
		return "", errors.New("read the database a pool's URL names: pgx does not parse the URL")
	}
	return testdb.DatabaseURL(dsn, config.Database)
}
