package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const taskImportDispatchTemplateEnv = "LEGION_E2E_TASK_IMPORT_DISPATCH_TEMPLATE"

var scratchDispatchTemplateName = regexp.MustCompile(`^dispatch_scratch_template_[0-9a-f]{32}$`)

var scratchTemplate scratchDispatchTemplate

type scratchDispatchTemplate struct {
	once            sync.Once
	server, name    string
	releaseOwnsDrop bool
	err             error
}

func prepareDaemonTemplateAlongside[T any](t *testing.T, start func() T) T {
	t.Helper()
	// Dispatch and the daemon use separate databases, so their template work can overlap.
	var migration sync.WaitGroup
	var prepared bool
	migration.Go(func() {
		prepared = t.Run("prepare-daemon-database", func(t *testing.T) {
			testpg.PreparedName(t)
		})
	})
	defer migration.Wait()
	rig := start()
	migration.Wait()
	if !prepared {
		t.FailNow()
	}
	return rig
}

func scratchDispatchClone(t *testing.T, root string) (binary, database string) {
	t.Helper()
	server := os.Getenv("LEGION_TEST_PG_DSN")
	if server == "" {
		testdb.PlainDatabase(t, "dispatch_scratch_test")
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
	if os.Getenv(taskImportDispatchTemplateEnv) != "" {
		fmt.Fprintf(os.Stderr, "scratch Dispatch: cloned %s from %s\n", name, template)
	}
	return binary, database
}

func scratchDispatchTemplateOf(t *testing.T, server, binary, root string) string {
	t.Helper()
	scratchTemplate.once.Do(func() {
		if name := os.Getenv(taskImportDispatchTemplateEnv); name != "" {
			scratchTemplate.err = scratchTemplate.shareTaskImportTemplate(t, server, binary, root, name)
			return
		}
		if os.Getenv("DISPATCH_TEST_BAZEL_TEMPLATE") == "1" {
			scratchTemplate.name, scratchTemplate.err = bazelDispatchTemplate(server)
			return
		}
		scratchTemplate.err = fmt.Errorf("the scratch Dispatch template of %s was not made: %s failed while it made it, and that test's output says why", binary, t.Name())
		scratchTemplate.err = scratchTemplate.build(t, server, binary, root, "")
	})
	if scratchTemplate.err != nil {
		t.Fatal(scratchTemplate.err)
	}
	return scratchTemplate.name
}

func taskImportDispatchTemplateReady(server, name string) (bool, error) {
	if !scratchDispatchTemplateName.MatchString(name) {
		return false, errors.New("invalid task import Dispatch template name")
	}
	ctx, cancel := context.WithDeadline(context.Background(), testwait.TeardownDeadline())
	defer cancel()
	admin, err := testdb.DatabaseURL(server, "postgres")
	if err != nil {
		return false, err
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return false, fmt.Errorf("connect to read the task import Dispatch template: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var ready bool
	err = conn.QueryRow(ctx, "select not datallowconn from pg_database where datname = $1", name).Scan(&ready)
	return ready, err
}

func (s *scratchDispatchTemplate) shareTaskImportTemplate(t *testing.T, server, binary, root, name string) error {
	t.Helper()
	ready, err := taskImportDispatchTemplateReady(server, name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		s.releaseOwnsDrop = true
		return s.build(t, server, binary, root, name)
	case err != nil:
		return err
	case !ready:
		return fmt.Errorf("task import Dispatch template %s did not finish migration", name)
	}
	s.name = name
	return nil
}

func dropTaskImportDispatchTemplate() error {
	server, name := os.Getenv("LEGION_TEST_PG_DSN"), os.Getenv(taskImportDispatchTemplateEnv)
	if _, err := taskImportDispatchTemplateReady(server, name); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	scratch := scratchDispatchTemplate{server: server, name: name}
	if err := scratch.drop(); err != nil {
		return fmt.Errorf("drop the task import Dispatch template %s: %w", name, err)
	}
	fmt.Fprintf(os.Stderr, "scratch Dispatch: dropped shared template %s\n", name)
	return nil
}

func bazelDispatchTemplate(server string) (string, error) {
	admin, err := testdb.DatabaseURL(server, "postgres")
	if err != nil {
		return "", err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return "", fmt.Errorf("connect to the admin database: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(ctx, "select datname from pg_database where starts_with(datname, 'dispatch_shared_v1_')")
	if err != nil {
		return "", fmt.Errorf("list the postgres_dispatch service's templates: %w", err)
	}
	name, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[string])
	if err != nil {
		return "", fmt.Errorf("find the one template of the postgres_dispatch service: %w", err)
	}
	return name, nil
}

func (s *scratchDispatchTemplate) build(t *testing.T, server, binary, root, name string) error {
	started := time.Now()
	if name == "" {
		var err error
		name, err = testdb.RandomName("dispatch_scratch_template")
		if err != nil {
			return err
		}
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
	boot := newScratchDispatch(t, root, binary, database, t.TempDir())
	t.Cleanup(func() { boot.stop() })
	boot.start()
	if !boot.stop() {
		return fmt.Errorf("the boot of the scratch Dispatch template %s did not stop cleanly; %s's output says how", name, t.Name())
	}
	booted, err := pgx.Connect(ctx, database)
	if err != nil {
		return fmt.Errorf("connect to the scratch Dispatch template %s: %w", name, err)
	}
	_, err = booted.Exec(ctx, "delete from duty_passes; delete from duty_holds")
	_ = booted.Close(ctx)
	if err != nil {
		return fmt.Errorf("delete the boot's duty_passes and duty_holds rows from the scratch Dispatch template %s: %w", name, err)
	}
	if _, err := conn.Exec(ctx, "alter database "+name+" with allow_connections false"); err != nil {
		return fmt.Errorf("close the scratch Dispatch template %s to connections: %w", name, err)
	}
	fmt.Fprintf(os.Stderr, "scratch Dispatch: booted template %s of %s in %s\n", name, binary, time.Since(started).Round(time.Millisecond))
	return nil
}

func scratchDispatchTemplateMain(run func() int) int {
	code := run()
	if scratchTemplate.server == "" || scratchTemplate.releaseOwnsDrop {
		return code
	}
	if err := scratchTemplate.drop(); err != nil {
		fmt.Fprintf(os.Stderr, "scratch Dispatch: drop the template %s: %v\n", scratchTemplate.name, err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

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
