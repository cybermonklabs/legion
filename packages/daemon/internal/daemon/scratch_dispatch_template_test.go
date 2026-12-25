package daemon

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const scratchDispatchTemplateEnv = "LEGION_TEST_SCRATCH_DISPATCH_TEMPLATE"

var scratchTemplate scratchDispatchTemplate

type scratchDispatchTemplate struct {
	once         sync.Once
	server, name string
	err          error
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
	server, binary := scratchDispatchInputs(t)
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

func scratchDispatchInputs(t *testing.T) (server, binary string) {
	t.Helper()
	server = os.Getenv("LEGION_TEST_PG_DSN")
	if server == "" {
		testdb.PlainDatabase(t, "dispatch_scratch_test")
	}
	return server, testbuild.EnvoyBinary(t, "./cmd/dispatch")
}

func scratchDispatchTemplateOf(t *testing.T, server, binary, root string) string {
	t.Helper()
	name, err := scratchTemplate.ready(t, server, binary, root)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func (s *scratchDispatchTemplate) ready(t *testing.T, server, binary, root string) (string, error) {
	if prepared := os.Getenv(scratchDispatchTemplateEnv); prepared != "" {
		return prepared, nil
	}
	s.once.Do(func() { s.err = s.build(t, server, binary, root) })
	return s.name, s.err
}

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
	home, err := os.MkdirTemp("", "dispatch-scratch-template-")
	if err != nil {
		return fmt.Errorf("make the home of the scratch Dispatch template %s's boot: %w", name, err)
	}
	boot := newScratchDispatch(t, root, binary, database, home)
	launched := boot.launch()
	stopped := boot.stop()
	if err := os.RemoveAll(home); err != nil {
		t.Errorf("remove the home of the scratch Dispatch template %s's boot: %v", name, err)
	}
	if launched != nil {
		return fmt.Errorf("boot the scratch Dispatch template %s: %w", name, launched)
	}
	if !stopped {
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

func scratchDispatchTemplateMain(run func() int) int {
	code := run()
	if scratchTemplate.name == "" {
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
