package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func migrationCommand(t *testing.T, binary, databaseURL string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), binary, args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=not-an-address", "BROKER_SIGNIN=invalid", "BROKER_SECRETS_STORE=not-a-store"}
	return cmd
}

func TestTheBinaryMigrateNeedsOnlyDatabaseSettingsAndReportsFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binary := buildBroker(t)
	dsn := storetest.DatabaseURL(t)
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for range 2 {
		out, err := migrationCommand(t, binary, dsn, migrateCommand).CombinedOutput()
		if exit := exitCodeOf(t, err); exit != 0 || !strings.Contains(string(out), "migrate: all migrations applied") {
			t.Fatalf("migrate = exit %d:\n%s", exit, out)
		}
		if strings.Contains(string(out), "broker listening") {
			t.Fatalf("migrate started serving: %s", out)
		}
	}
	check, err := st.CheckVersions(ctx)
	if err != nil || !check.OK() || len(check.Pending) != 0 {
		t.Fatalf("migrate left versions = %+v, %v", check, err)
	}
	if _, err := st.Pool.Exec(ctx, "update broker_schema_migrations set name='0001_other.up.sql' where version=1"); err != nil {
		t.Fatal(err)
	}
	out, err := migrationCommand(t, binary, dsn, migrateCommand).CombinedOutput()
	if exit := exitCodeOf(t, err); exit != 1 || !strings.Contains(string(out), "migrations refused") {
		t.Fatalf("migrate identity failure = exit %d:\n%s", exit, out)
	}
	out, err = migrationCommand(t, binary, "", migrateCommand).CombinedOutput()
	if exit := exitCodeOf(t, err); exit != 2 || !strings.Contains(string(out), "BROKER_DATABASE_URL is required") {
		t.Fatalf("migrate missing configuration = exit %d:\n%s", exit, out)
	}
	out, err = migrationCommand(t, binary, "not-a-postgres-dsn", migrateCommand).CombinedOutput()
	if exit := exitCodeOf(t, err); exit != 2 || !strings.Contains(string(out), "BROKER_DATABASE_URL") {
		t.Fatalf("migrate malformed configuration = exit %d:\n%s", exit, out)
	}
}

func TestTheBinaryMigrateCancelsOnInterruptAndTerminate(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			ctx := testwait.Context(t)
			dsn := storetest.DatabaseURL(t)
			st, err := store.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			held, err := st.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Rollback(context.Background())
			if err := advisory.Xact(ctx, held, advisory.Migrate()); err != nil {
				t.Fatal(err)
			}
			cmd := migrationCommand(t, binary, dsn, migrateCommand)
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer cmd.Process.Kill()
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			testwait.Until(t, "migrate waiting on the held boot key", func() (bool, bool) {
				var waiting bool
				if err := st.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where datname=current_database() and $1=any(pg_blocking_pids(pid)))`, int32(held.Conn().PgConn().PID())).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting, waiting
			})
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if exit := exitCodeOf(t, testwait.Receive(t, "signal-cancelled migrate", done)); exit != 1 {
				t.Fatalf("signal-cancelled migrate = exit %d:\n%s", exit, output.String())
			}
			var exists bool
			if err := st.Pool.QueryRow(ctx, "select to_regclass('broker_schema_migrations') is not null").Scan(&exists); err != nil || exists {
				t.Fatalf("cancelled migration created a version table=%t, %v", exists, err)
			}
		})
	}
}

func TestDatabasePoolMetricReadsTheServingPoolConfigurations(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	work, err := st.WorkPool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := metrics.New()
	registerDatabasePools(r, st.Pool, work)
	text := string(r.Text("broker_db_pool_max_connections"))
	for _, want := range []string{fmt.Sprintf(`broker_db_pool_max_connections{pool="request"} %d`, st.Pool.Config().MaxConns), `broker_db_pool_max_connections{pool="work"} 4`} {
		if !strings.Contains(text, want) {
			t.Fatalf("pool gauge lacks %q:\n%s", want, text)
		}
	}
}
