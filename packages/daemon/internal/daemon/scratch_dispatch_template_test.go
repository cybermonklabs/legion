package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// scratchDispatchTemplates holds, for each Dispatch binary of this process's build that a scratch
// Dispatch runs (testbuild.EnvoyBinary's path), the database one boot of that binary migrated,
// which every scratch Dispatch of the binary takes a file copy of (scratchDispatchClone). A boot
// on an empty database runs every one of Dispatch's migrations before it serves, 13 to 18 s in a
// Legion pod; a boot on a copy of a database Dispatch booted on once serves in under a second.
// The key is the binary, so a process that ran two builds makes one template for each.
// scratchDispatchTemplatesMain drops every template once the package's tests have run.
var scratchDispatchTemplates struct {
	mu       sync.Mutex
	byBinary map[string]*scratchDispatchTemplate
}

// scratchDispatchTemplate is one binary's template, made by the first test that asks for it
// while every other test that asks waits on that build (once).
type scratchDispatchTemplate struct {
	once sync.Once
	// server is LEGION_TEST_PG_DSN as the test that made the template read it, and name the
	// database, set as soon as it exists, so scratchDispatchTemplatesMain also drops a template
	// whose build failed after its creation.
	server, name string
	// err is why no test may clone the template. The build sets it before it starts and clears it
	// when it ends, so a build that a t.Fatal of its test ended halfway (a start that failed) leaves
	// every later caller an error rather than a template with no name, or with no boot in it.
	err error
}

// scratchDispatchClone builds this process's Dispatch binary (testbuild.EnvoyBinary) and answers
// it with the URL of a new database for it on LEGION_TEST_PG_DSN's server: a file copy of the
// binary's template (scratchDispatchTemplateOf), with JIT off, as a URL with no pgxpool key (a
// child process reads it). The database is dropped at the test's end as testdb.PlainDatabase
// drops its own. root is the checkout the scratch Dispatch runs in (scratchDispatchOptions.root),
// which the template's boot, when this call makes it, runs in too.
func scratchDispatchClone(t *testing.T, root string) (binary, database string) {
	t.Helper()
	server := os.Getenv("LEGION_TEST_PG_DSN")
	if server == "" {
		t.Skip(testdb.SkipMessage)
	}
	binary = testbuild.EnvoyBinary(t, "./cmd/dispatch")
	template := scratchDispatchTemplateOf(t, server, binary, root)
	name, err := testdb.RandomName("dispatch_scratch_test")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := testdb.DatabaseURL(server, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	database, err = testdb.DatabaseURL(server, name)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect to the admin database: %v", err)
	}
	if _, err := conn.Exec(ctx, "create database "+name+" template "+template+" strategy file_copy"); err != nil {
		_ = conn.Close(ctx)
		t.Fatalf("clone %s from the scratch Dispatch template %s: %v", name, template, err)
	}
	t.Cleanup(func() {
		ctx, cancel := testwait.TeardownContext(t)
		defer cancel()
		defer func() { _ = conn.Close(context.Background()) }()
		if err := testdb.Drop(ctx, conn, name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	if _, err := conn.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatalf("turn JIT off on %s: %v", name, err)
	}
	return binary, database
}

// scratchDispatchTemplateOf is the name of binary's template on server, made by the first caller
// (scratchDispatchTemplate.build). A build that failed fails that caller and every later one with
// its error; no caller falls back to an empty database.
func scratchDispatchTemplateOf(t *testing.T, server, binary, root string) string {
	t.Helper()
	scratchDispatchTemplates.mu.Lock()
	if scratchDispatchTemplates.byBinary == nil {
		scratchDispatchTemplates.byBinary = map[string]*scratchDispatchTemplate{}
	}
	template := scratchDispatchTemplates.byBinary[binary]
	if template == nil {
		template = &scratchDispatchTemplate{}
		scratchDispatchTemplates.byBinary[binary] = template
	}
	scratchDispatchTemplates.mu.Unlock()
	template.once.Do(func() {
		template.err = fmt.Errorf("the scratch Dispatch template of %s was not made: %s failed while it made it, and that test's output says why", binary, t.Name())
		template.err = template.build(t, server, binary, root)
	})
	if template.err != nil {
		t.Fatal(template.err)
	}
	return template.name
}

// build creates the template on server (create database … strategy file_copy, then JIT off, as
// testdb's create does), boots binary's scratch Dispatch on it once with NATS off, no setting of
// a caller's and a home directory of its own, so Dispatch migrates it and runs its boot, and stops
// it. It then deletes every duty_passes row, the only rows a boot writes that time a later boot
// (each periodic duty's boundary): a fresh database holds none, so a clone's duties run at its
// boot as a fresh boot's do. Last it closes the template to connections, so no session holds it
// while a test clones it, and writes one line to stderr naming it and how long it took.
func (s *scratchDispatchTemplate) build(t *testing.T, server, binary, root string) error {
	started := time.Now()
	name, err := testdb.RandomName("dispatch_scratch_template")
	if err != nil {
		return err
	}
	admin, err := testdb.DatabaseURL(server, "postgres")
	if err != nil {
		return err
	}
	database, err := testdb.DatabaseURL(server, name)
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return fmt.Errorf("connect to the admin database: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, "create database "+name+" strategy file_copy"); err != nil {
		return fmt.Errorf("create the scratch Dispatch template %s: %w", name, err)
	}
	s.server, s.name = server, name
	if _, err := conn.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return fmt.Errorf("turn JIT off on the scratch Dispatch template %s: %w", name, err)
	}
	boot := &scratchDispatch{
		t: t, binary: binary, dir: filepath.Join(root, "packages", "envoy"),
		webDist: filepath.Join(root, "packages", "dispatch", "web", "dist"), database: database,
		token: scratchAgentToken, home: t.TempDir(),
	}
	// The cleanup stops a server whose start failed the test before it was ready.
	t.Cleanup(func() { boot.stop() })
	boot.start()
	if !boot.stop() {
		return fmt.Errorf("the boot of the scratch Dispatch template %s did not stop cleanly; %s's output says how", name, t.Name())
	}
	booted, err := pgx.Connect(ctx, database)
	if err != nil {
		return fmt.Errorf("connect to the scratch Dispatch template %s: %w", name, err)
	}
	_, err = booted.Exec(ctx, "delete from duty_passes")
	_ = booted.Close(ctx)
	if err != nil {
		return fmt.Errorf("delete the boot's duty_passes rows from the scratch Dispatch template %s: %w", name, err)
	}
	if _, err := conn.Exec(ctx, "alter database "+name+" with allow_connections false"); err != nil {
		return fmt.Errorf("close the scratch Dispatch template %s to connections: %w", name, err)
	}
	fmt.Fprintf(os.Stderr, "scratch Dispatch: booted template %s of %s in %s\n", name, binary, time.Since(started).Round(time.Millisecond))
	return nil
}

// scratchDispatchTemplatesMain runs the package's tests, then drops every scratch Dispatch
// template a test made, answering run's code: 1 instead of 0 when a drop failed, which it prints,
// so a template left behind is a red run. Each clone is its test's, dropped in that test's
// cleanup, so none holds a template by then. It composes with the package's other wrappers as
// testbuild.Main does.
func scratchDispatchTemplatesMain(run func() int) int {
	code := run()
	scratchDispatchTemplates.mu.Lock()
	defer scratchDispatchTemplates.mu.Unlock()
	for _, template := range scratchDispatchTemplates.byBinary {
		if template.name == "" {
			continue
		}
		if err := template.drop(); err != nil {
			fmt.Fprintf(os.Stderr, "scratch Dispatch: drop the template %s: %v\n", template.name, err)
			if code == 0 {
				code = 1
			}
		}
	}
	return code
}

// drop drops the template, bounded by the test binary's teardown deadline.
func (s *scratchDispatchTemplate) drop() error {
	ctx, cancel := context.WithDeadline(context.Background(), testwait.TeardownDeadline())
	defer cancel()
	admin, err := testdb.DatabaseURL(s.server, "postgres")
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return fmt.Errorf("connect to the admin database: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	return testdb.Drop(ctx, conn, s.name)
}
