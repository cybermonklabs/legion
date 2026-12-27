package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func dispatchPostgresOptions(t *testing.T) dispatchOptions {
	t.Helper()
	environment := map[string]string{}
	for _, name := range []string{
		"PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGPASSFILE", "PGAPPNAME",
		"PGCONNECT_TIMEOUT", "PGSSLMODE", "PGSSLKEY", "PGSSLCERT", "PGSSLCERTMODE", "PGSSLSNI",
		"PGSSLROOTCERT", "PGSSLPASSWORD", "PGSSLNEGOTIATION", "PGTARGETSESSIONATTRS", "PGSERVICE",
		"PGSERVICEFILE", "PGTZ", "PGOPTIONS", "PGMINPROTOCOLVERSION", "PGMAXPROTOCOLVERSION",
		"PGCHANNELBINDING", "PGREQUIREAUTH", "SSL_CERT_FILE", "SSL_CERT_DIR",
	} {
		if value, present := os.LookupEnv(name); present {
			environment[name] = value
		}
	}
	home := t.TempDir()
	if parentHome, err := os.UserHomeDir(); err == nil {
		parentHome, err = filepath.Abs(parentHome)
		if err != nil {
			t.Fatal("resolve the fixture's PostgreSQL home directory")
		}
		for _, name := range []string{".pgpass", ".pg_service.conf", ".postgresql"} {
			if err := os.Symlink(filepath.Join(parentHome, name), filepath.Join(home, name)); err != nil {
				t.Fatal("link the fixture's default PostgreSQL configuration")
			}
		}
	}
	environment["HOME"] = home
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal("find the fixture's PostgreSQL working directory")
	}
	return dispatchOptions{Dir: dir, Env: environment}
}

func waitForApplicationChildBehind(t *testing.T, database *store.Store, holder pgx.Tx, process *cmdtest.Process, application string) {
	t.Helper()
	testwait.Until(t, "the named child backend to queue behind the held table", func() (uint32, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("the child exited before reaching the held table:\n%s", process.Output)
		default:
		}
		rows, err := database.Pool.Query(t.Context(), `select pid from pg_stat_activity where datname = current_database() and application_name = $1`, application)
		if err != nil {
			t.Fatal(err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatal(err)
		}
		for _, pid := range pids {
			queued, err := storetest.QueuedBehind(t.Context(), holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return pid, true
			}
		}
		return 0, false
	})
}

func TestDispatchChildSelectsApplicationNameAfterConnectionExpansion(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		query       string
		application string
	}{
		{"literal hash and later alias", "dispatch.identity_probe=before#after&Application_Name=late-name&connect_timeout=9", "dispatch-child-identity"},
		{"case escaped and raw-space aliases", "Application_Name=first&%61pplication_name=second& application_NAME =third", "dispatch-child-identity"},
		{"opaque options assign application name", "options=-c%20application_name%3Doptions-name%20-c%20lock_timeout%3D0", "dispatch-child-identity"},
		{"explicit empty identity", "application_name=dsn-name", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			dsn := database.Pool.Config().ConnString()
			options := dispatchPostgresOptions(t)
			env := options.Env
			if row.query != "" {
				separator := "?"
				if strings.Contains(dsn, "?") {
					separator = "&"
				}
				dsn += separator + row.query
			}
			env["DATABASE_URL"] = dsn
			env["PGAPPNAME"] = "environment-name"
			named := namedApplication(env, row.application)
			if _, leaked := env["DISPATCH_TEST_APPLICATION_NAME"]; leaked || named["DATABASE_URL"] != dsn {
				t.Fatal("selecting the child identity changed the supplied DSN or environment")
			}
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(t.Context(), `lock table schema_migrations in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			options.Env = named
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
			waitForApplicationChildBehind(t, database, holder, process.Process, row.application)
			if err := process.Cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			process.WaitExit(t, "the identity proof killed its held child")
		})
	}
}

func TestDispatchChildApplicationNameHonorsFinalWithoutAndEmptyDatabaseURL(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		env     map[string]string
		without []string
		want    string
	}{
		{"without removes identity before gate", map[string]string{"DISPATCH_TEST_APPLICATION_NAME": "hidden-identity", "DISPATCH_TEST_HOOKS": ""}, []string{"DISPATCH_TEST_APPLICATION_NAME", "DISPATCH_TEST_POOL_BUDGET", "DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY"}, ""},
		{"present empty database URL wins", map[string]string{"DATABASE_URL": "", "DISPATCH_TEST_APPLICATION_NAME": "hidden-identity"}, nil, "DATABASE_URL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			if row.want == "" {
				row.env["DISPATCH_PARENT_STATUS_RULE_PROJECTS"] = "invalid-value"
				row.want = "DISPATCH_PARENT_STATUS_RULE_PROJECTS"
			}
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: row.env, Without: row.without})
			process.WaitExit(t, "the final child environment refuses startup")
			output := process.Output.String()
			if process.Cmd.ProcessState.ExitCode() != 1 || !strings.Contains(output, row.want) {
				t.Fatalf("child did not refuse %s:\n%s", row.want, output)
			}
			if strings.Contains(output, "hidden-identity") || strings.Contains(output, "DISPATCH_TEST_APPLICATION_NAME") {
				t.Fatalf("the removed or unneeded identity changed the refusal:\n%s", output)
			}
		})
	}
}

func TestMigrateChildrenSelectApplicationName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		args []string
	}{
		{"migrate", []string{"migrate"}},
		{"migrate wait", []string{"migrate", "wait"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(t.Context(), `lock table schema_migrations in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			options := dispatchPostgresOptions(t)
			env := migrateEnv(t, database.Pool.Config().ConnString())
			for name, value := range env {
				options.Env[name] = value
			}
			const application = "dispatch-migrate-child-identity"
			options.Env["DISPATCH_TEST_HOOKS"] = "1"
			command := releaseCommand(t, namedApplication(options.Env, application), row.args...)
			command.Dir = options.Dir
			process := cmdtest.Start(t, row.name, command)
			waitForApplicationChildBehind(t, database, holder, process, application)
			if err := process.Cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			process.WaitExit(t, "the identity proof killed its held migration child")
		})
	}
}
