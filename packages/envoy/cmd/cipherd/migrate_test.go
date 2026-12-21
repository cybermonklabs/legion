package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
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
	fixture := storetest.Empty(t)
	st, err := store.Open(ctx, fixture.ServingURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for range 2 {
		out, err := migrationCommand(t, binary, fixture.MigrationURL, migrateCommand).CombinedOutput()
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
	admin := connectToBroker(t, fixture.AdminURL)
	if _, err := admin.Exec(ctx, "update broker_schema_migrations set name='0001_other.up.sql' where version=1"); err != nil {
		t.Fatal(err)
	}
	out, err := migrationCommand(t, binary, fixture.MigrationURL, migrateCommand).CombinedOutput()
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
			fixture := storetest.Empty(t)
			admin := connectToBroker(t, fixture.AdminURL)
			observer := connectToBroker(t, fixture.AdminURL)
			held, err := admin.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Rollback(context.Background())
			if err := advisory.Xact(ctx, held, advisory.Migrate()); err != nil {
				t.Fatal(err)
			}
			cmd := migrationCommand(t, binary, fixture.MigrationURL, migrateCommand)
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
				if err := observer.QueryRow(ctx, `select exists(select from pg_stat_activity where datname=current_database() and $1=any(pg_blocking_pids(pid)))`, int32(held.Conn().PgConn().PID())).Scan(&waiting); err != nil {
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
			if err := observer.QueryRow(ctx, "select to_regclass('broker_schema_migrations') is not null").Scan(&exists); err != nil || exists {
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

// servingMigrations reads the actual source inventory embedded by buildBroker,
// not the database's rows, so a missing interior version cannot disappear from the test.
func servingMigrations(t *testing.T) []pgmigrate.Migration {
	t.Helper()
	return servingMigrationsFrom(t, filepath.Join("..", ".."))
}

// servingMigrationsFrom is the embedded migration inventory of the broker source whose envoy
// module is module, in embedded order.
func servingMigrationsFrom(t *testing.T, module string) []pgmigrate.Migration {
	t.Helper()
	set, err := pgmigrate.LoadBuilt(os.DirFS(filepath.Join(module, "internal", "cipher", "store")), "migrations")
	if err != nil || len(set) < 4 {
		t.Fatalf("load the broker's embedded migrations: %d files, %v", len(set), err)
	}
	return set
}

func openServingDatabase(t *testing.T, dsn string) *store.Store {
	t.Helper()
	st, err := store.Open(testwait.Context(t), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func migrateServingDatabase(t *testing.T, binary, dsn string) {
	t.Helper()
	out, err := migrationCommand(t, binary, storetest.MigrationURL(t, dsn), migrateCommand).CombinedOutput()
	if exit := exitCodeOf(t, err); exit != 0 {
		t.Fatalf("explicit migrate = exit %d:\n%s", exit, out)
	}
}

// runnerDSN is dsn with application_name set to app, the marker a database-side observation
// selects that process's own sessions by. testdb.DatabaseURL keeps every other query pair of dsn
// as dsn wrote it.
func runnerDSN(t *testing.T, dsn, app string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		t.Fatal("test database URL does not parse")
	}
	return testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "application_name="+app)
}

// servingVersionSnapshot includes NULLs and every stored field, including applied_at.
func servingVersionSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.Pool.QueryRow(testwait.Context(t), `select coalesce(json_agg(v order by version)::text, '[]')
		from (select version, name, checksum, applied_checksum, applied_at from broker_schema_migrations) v`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func requireServingVersionsUnchanged(t *testing.T, st *store.Store, before string) {
	t.Helper()
	if after := servingVersionSnapshot(t, st); after != before {
		t.Fatalf("serving changed version rows:\nbefore: %s\nafter:  %s", before, after)
	}
}

func servingRefusal(t *testing.T, binary, dsn string, want ...string) string {
	t.Helper()
	p := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: []string{
		"BROKER_DATABASE_URL=" + dsn,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + writeTempFile(t, "empty-secrets.json", []byte(`{"secrets":[]}`)),
	}})
	testwait.Until(t, "the schema refusal before any listener", func() (string, bool) {
		log := p.Log()
		if strings.Contains(log, "listening") {
			t.Fatalf("broker listened instead of refusing its schema:\n%s", log)
		}
		select {
		case <-p.Exited:
			return log, true
		default:
			return log, false
		}
	})
	log := p.Log()
	if p.Cmd.ProcessState.Success() || strings.Contains(log, "listening") {
		t.Fatalf("want a nonzero exit before any listener:\n%s", log)
	}
	for _, text := range want {
		if !strings.Contains(log, text) {
			t.Errorf("schema refusal lacks %q:\n%s", text, log)
		}
	}
	return log
}

func missingServingMigration(t *testing.T, binary, dsn string, migration pgmigrate.Migration) string {
	t.Helper()
	return servingRefusal(t, binary, dsn,
		fmt.Sprintf("missing required migration %d", migration.Version), migration.Name, "envoy-broker migrate")
}

// The agent-tier secret a startup fixture's broker serves to the fixture's launcher service, so
// its pod is granted it without a person and releases its value.
const (
	startupSecret      = "STARTUP_KEY"
	startupSecretValue = "startup-value"
)

// startupFixture is an approval fixture whose memory store holds the agent-tier secret its
// launcher service's pods are granted without a person.
func startupFixture(t *testing.T) approvalFixture {
	t.Helper()
	f := newApprovalFixture(t)
	secrets := `{"secrets":[{"name":"` + testSecretsPrefix + `startup-key","tags":{"owner":"` + approvalLauncherService + `","tier":"agent"},"value":"` + startupSecretValue + `"}]}`
	if err := os.WriteFile(f.secrets, []byte(secrets), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// serveMigrationRoutes exercises the real authenticated login, enrollment, request
// and value release after health. Each caller owns migration or deliberate refusal.
func serveMigrationRoutes(t *testing.T, binary, dsn string) *brokerProcess {
	t.Helper()
	f := startupFixture(t)
	f.binary = binary
	p := f.start(t, dsn, "http://127.0.0.1:0")
	requireHealthy(t, p.Addr)
	pods := podBroker{t: t, base: "http://" + p.Addr, issuer: f.issuer, key: f.podKey, audience: approvalPodAudience}
	launcher := pods.logIn(approvalLauncherService, approvalLauncherAccount)
	pod := pods.enroll(launcher, "startup-pod", approvalPodAccount, "")
	reply := pods.ask(pod, startupSecret)
	if reply.State != "granted" || reply.GrantID == nil {
		t.Fatalf("startup authenticated request = %+v, want granted", reply)
	}
	if got := pods.values(pod, *reply.GrantID)[startupSecret]; got != startupSecretValue {
		t.Fatalf("startup authenticated release = %q, want %s", got, startupSecretValue)
	}
	return p
}

func TestServeRefusesEveryMissingEmbeddedMigration(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	for _, migration := range servingMigrations(t) {
		t.Run(migration.Name, func(t *testing.T) {
			t.Parallel()
			dsn := storetest.URL(t)
			st := openServingDatabase(t, dsn)
			if tag, err := storetest.AdminPool(t, st.Pool).Exec(testwait.Context(t), "delete from broker_schema_migrations where version=$1::bigint", migration.Version); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("remove required migration %d: %s, %v", migration.Version, tag, err)
			}
			before := servingVersionSnapshot(t, st)
			missingServingMigration(t, binary, dsn, migration)
			requireServingVersionsUnchanged(t, st, before)
		})
	}
}

// ddlServingApplication is the application_name (runnerDSN) of the serving process whose DDL
// attempts installDDLRecorder counts in the sequence serving_ddl_attempts.
const ddlServingApplication = "cipher-serving-no-ddl"

// installDDLRecorder installs, as the database's administrator, a ddl_command_start event trigger
// that counts each DDL statement a session named ddlServingApplication attempts in the sequence
// serving_ddl_attempts, and each one its calibration session attempts in calibration_ddl_attempts.
// It then calibrates the recorder with one rolled-back no-op DDL statement and answers the reader
// of either count; the caller judges that the calibration counted exactly one attempt. Event
// triggers run before existence checks, so the no-op CREATE TABLE IF NOT EXISTS is seen, and
// sequences keep nextval across rollback, so a DDL attempt that fails cannot erase its count.
func installDDLRecorder(t *testing.T, pool *pgxpool.Pool) (readAttempts func(sequence string) int64) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := pool.Exec(ctx, `
		create sequence serving_ddl_attempts;
		create sequence calibration_ddl_attempts;
		create function record_startup_ddl() returns event_trigger language plpgsql security definer set search_path from current as $$
		begin
			if current_setting('application_name') = '`+ddlServingApplication+`' then
				perform nextval('serving_ddl_attempts');
			elsif current_setting('application_name') = 'cipher-ddl-calibration' then
				perform nextval('calibration_ddl_attempts');
			end if;
		end $$;
		create event trigger record_startup_ddl on ddl_command_start execute function record_startup_ddl()`); err != nil {
		t.Fatalf("install the ddl_command_start recorder as administrator: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `set local application_name='cipher-ddl-calibration'; create table if not exists broker_schema_migrations (version bigint)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	return func(sequence string) int64 {
		t.Helper()
		var count int64
		if err := pool.QueryRow(ctx, "select case when is_called then last_value else 0 end from "+sequence).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
}

func TestServeRunsNoDDL(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	st := openServingDatabase(t, dsn)
	readAttempts := installDDLRecorder(t, storetest.AdminPool(t, st.Pool))
	if got := readAttempts("calibration_ddl_attempts"); got != 1 {
		t.Fatalf("rolled-back no-op DDL calibration recorded %d attempts, want one", got)
	}
	serveMigrationRoutes(t, buildBroker(t), runnerDSN(t, dsn, ddlServingApplication))
	if got := readAttempts("serving_ddl_attempts"); got != 0 {
		t.Fatalf("head serving attempted %d DDL statements, want none", got)
	}
}

// advisoryClassHeld is whether the backend pid holds the advisory registry's class className
// (advisory.Classes), as a granted advisory lock in pg_locks.
func advisoryClassHeld(t *testing.T, pool *pgxpool.Pool, pid int32, className string) bool {
	t.Helper()
	var expression string
	for _, class := range advisory.Classes() {
		if class.Name == className {
			expression = class.Expression
		}
	}
	if expression == "" {
		t.Fatalf("no advisory registry class %s", className)
	}
	var held bool
	if err := pool.QueryRow(testwait.Context(t), `select exists(select from pg_locks where pid=$1 and locktype='advisory' and granted
		and classid::bigint=(((`+expression+`)::bigint >> 32) & 4294967295)
		and objid::bigint=((`+expression+`)::bigint & 4294967295) and objsubid=1)`, pid).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestServeTakesNoMigrationLock(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"migrate-xact", "migration-runner-session"} {
		t.Run(name, func(t *testing.T) {
			dsn := storetest.URL(t)
			st := openServingDatabase(t, dsn)
			ctx := testwait.Context(t)
			holder, err := pgx.Connect(ctx, storetest.AdminURL(t, dsn))
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Close(context.Background())
			className := "migrate"
			if name == "migrate-xact" {
				tx, err := holder.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				if err := advisory.Xact(ctx, tx, advisory.Migrate()); err != nil {
					t.Fatal(err)
				}
			} else {
				className = "migration-runner"
				release, err := advisory.Hold(ctx, holder, advisory.MigrationRunner())
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := release(context.Background()); err != nil {
						t.Error(err)
					}
				}()
			}
			requireHeld := func() {
				t.Helper()
				if !advisoryClassHeld(t, st.Pool, int32(holder.PgConn().PID()), className) {
					t.Fatalf("registry %s holder no longer holds its class", className)
				}
			}
			requireHeld()
			serveMigrationRoutes(t, buildBroker(t), dsn)
			requireHeld()
		})
	}
}

func TestServeRefusesAnAbsentVersionTable(t *testing.T) {
	t.Parallel()
	first := servingMigrations(t)[0]
	for _, name := range []string{"absent", "empty"} {
		t.Run(name, func(t *testing.T) {
			fixture := storetest.Empty(t)
			dsn := fixture.ServingURL
			admin := connectToBroker(t, fixture.AdminURL)
			ctx := testwait.Context(t)
			if name == "empty" {
				if _, err := admin.Exec(ctx, `create table broker_schema_migrations (version bigint primary key, applied_at timestamptz not null default now());
					alter table broker_schema_migrations owner to cipher_migrate;
					grant select on broker_schema_migrations to cipher_serving`); err != nil {
					t.Fatal(err)
				}
			}
			missingServingMigration(t, buildBroker(t), dsn, first)
			var tables, columns int
			if err := admin.QueryRow(ctx, `select count(distinct table_name), count(*) from information_schema.columns where table_schema=current_schema()`).Scan(&tables, &columns); err != nil {
				t.Fatal(err)
			}
			if name == "absent" {
				if tables != 0 {
					t.Fatalf("refused empty database gained %d tables", tables)
				}
			} else {
				var rows int
				if err := admin.QueryRow(ctx, "select count(*) from broker_schema_migrations").Scan(&rows); err != nil || rows != 0 || tables != 1 || columns != 2 {
					t.Fatalf("empty version table after refusal: rows=%d tables=%d columns=%d, %v; want 0/1/2", rows, tables, columns, err)
				}
			}
		})
	}
}

func TestServeRefusesASchemaThatLacksItsMigration(t *testing.T) {
	t.Parallel()
	set := servingMigrations(t)
	last := set[len(set)-1]
	dsn := storetest.URL(t)
	st := openServingDatabase(t, dsn)
	if _, err := storetest.AdminPool(t, st.Pool).Exec(testwait.Context(t), "delete from broker_schema_migrations where version=$1::bigint", last.Version); err != nil {
		t.Fatal(err)
	}
	before := servingVersionSnapshot(t, st)
	missingServingMigration(t, buildBroker(t), dsn, last)
	requireServingVersionsUnchanged(t, st, before)
}

func TestServeRefusesAnInteriorMigrationHole(t *testing.T) {
	t.Parallel()
	set := servingMigrations(t)
	dsn := storetest.URL(t)
	st := openServingDatabase(t, dsn)
	if _, err := storetest.AdminPool(t, st.Pool).Exec(testwait.Context(t), "delete from broker_schema_migrations where version in ($1::bigint, $2::bigint)", set[1].Version, set[2].Version); err != nil {
		t.Fatal(err)
	}
	before := servingVersionSnapshot(t, st)
	missingServingMigration(t, buildBroker(t), dsn, set[1])
	requireServingVersionsUnchanged(t, st, before)
}

func TestServeStartsWithAdditionalDatabaseVersions(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	st := openServingDatabase(t, dsn)
	if _, err := storetest.AdminPool(t, st.Pool).Exec(testwait.Context(t), `insert into broker_schema_migrations (version, name, checksum, applied_checksum)
		values (99991231000000, '99991231000000_future.up.sql', 'future identity', 'future text'),
		       (99991231000001, null, null, null)`); err != nil {
		t.Fatal(err)
	}
	before := servingVersionSnapshot(t, st)
	serveMigrationRoutes(t, buildBroker(t), dsn)
	requireServingVersionsUnchanged(t, st, before)
}

func TestServeAcceptsANamelessVersionWithoutWritingIt(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	st := openServingDatabase(t, dsn)
	first := servingMigrations(t)[0]
	if _, err := storetest.AdminPool(t, st.Pool).Exec(testwait.Context(t), "update broker_schema_migrations set name=null where version=$1::bigint", first.Version); err != nil {
		t.Fatal(err)
	}
	before := servingVersionSnapshot(t, st)
	p := serveMigrationRoutes(t, buildBroker(t), dsn)
	requireServingVersionsUnchanged(t, st, before)
	p.Terminate(t)
	if err := p.AwaitExit(t); err != nil {
		t.Fatal(err)
	}
	migrateServingDatabase(t, buildBroker(t), dsn)
	var name string
	if err := st.Pool.QueryRow(testwait.Context(t), "select name from broker_schema_migrations where version=$1::bigint", first.Version).Scan(&name); err != nil || name != first.RecordedIdentity().Name {
		t.Fatalf("explicit migrate filled name=%q, %v; want %s", name, err, first.RecordedIdentity().Name)
	}
}

func TestServeRefusesAnIncompatibleRecordedIdentity(t *testing.T) {
	t.Parallel()
	first := servingMigrations(t)[0]
	for _, name := range []string{"identity", "applied-text", "pending-and-refusal"} {
		t.Run(name, func(t *testing.T) {
			dsn := storetest.URL(t)
			st := openServingDatabase(t, dsn)
			admin := storetest.AdminPool(t, st.Pool)
			ctx := testwait.Context(t)
			version := first
			if name == "pending-and-refusal" {
				version = servingMigrations(t)[1]
				if _, err := admin.Exec(ctx, "create table saved_version as select * from broker_schema_migrations where version=$1::bigint", first.Version); err != nil {
					t.Fatal(err)
				}
				if _, err := admin.Exec(ctx, "delete from broker_schema_migrations where version=$1::bigint", first.Version); err != nil {
					t.Fatal(err)
				}
			}
			column, value := "name", fmt.Sprintf("%04d_other.up.sql", version.Version)
			if name == "applied-text" {
				column, value = "applied_checksum", strings.Repeat("f", 64)
			}
			if _, err := admin.Exec(ctx, "update broker_schema_migrations set "+column+"=$1 where version=$2::bigint", value, version.Version); err != nil {
				t.Fatal(err)
			}
			before := servingVersionSnapshot(t, st)
			if name == "pending-and-refusal" {
				log := missingServingMigration(t, buildBroker(t), dsn, first)
				if strings.Contains(log, "is recorded as") {
					t.Fatalf("identity refusal took precedence over pending:\n%s", log)
				}
				requireServingVersionsUnchanged(t, st, before)
				if _, err := admin.Exec(ctx, "insert into broker_schema_migrations select * from saved_version"); err != nil {
					t.Fatal(err)
				}
				before = servingVersionSnapshot(t, st)
			}
			servingRefusal(t, buildBroker(t), dsn, fmt.Sprintf("version %d", version.Version), value, version.Identity().String())
			requireServingVersionsUnchanged(t, st, before)
		})
	}
	t.Run("accepted-replacement", func(t *testing.T) {
		database := storetest.Empty(t)
		dsn := database.ServingURL
		migrateServingDatabase(t, buildBroker(t), dsn)
		st := openServingDatabase(t, dsn)
		before := servingVersionSnapshot(t, st)
		var recordedName, recordedChecksum, applied string
		if err := st.Pool.QueryRow(testwait.Context(t), "select name, checksum, applied_checksum from broker_schema_migrations where version=$1::bigint", first.Version).Scan(&recordedName, &recordedChecksum, &applied); err != nil {
			t.Fatalf("replacement fixture needs the original non-null identity and applied text: %v", err)
		}
		if recordedName != first.Name || recordedChecksum != first.Checksum || applied != first.Checksum {
			t.Fatalf("replacement fixture database does not record the original file: %s %s %s", recordedName, recordedChecksum, applied)
		}
		commentEdit := first.SQL + "\n-- harmless accepted-replacement fixture edit\n"
		fixtureText := commentEdit + "-- replaces: " + first.Identity().String() + "\n"
		if pgmigrate.Checksum([]byte(fixtureText)) == recordedChecksum || pgmigrate.Checksum([]byte(commentEdit)) == recordedChecksum {
			t.Fatal("replacement fixture/control must change the original file's checksum")
		}
		fixture := buildReplacementBroker(t, first.Name, fixtureText)
		t.Log("starting the accepted-replacement child-binary fixture")
		p := serveMigrationRoutes(t, fixture, dsn)
		requireServingVersionsUnchanged(t, st, before)
		p.Terminate(t)
		if err := p.AwaitExit(t); err != nil {
			t.Fatal(err)
		}
		// Remove only the declaration, retaining exactly the independent comment edit.
		control := buildReplacementBroker(t, first.Name, commentEdit)
		compared := pgmigrate.Identity{Name: first.Name, Checksum: pgmigrate.Checksum([]byte(commentEdit))}
		servingRefusal(t, control, dsn, fmt.Sprintf("version %d", first.Version), first.Identity().String(), compared.String())
		requireServingVersionsUnchanged(t, st, before)
	})
}

// buildReplacementBroker is buildReplacementBrokerFrom this test's own module.
func buildReplacementBroker(t *testing.T, name, text string) string {
	t.Helper()
	return buildReplacementBrokerFrom(t, "", name, text)
}

// buildReplacementBrokerFrom builds the broker of the envoy module module, or of this test's own
// module when module is "", with only the embedded SQL of migration name replaced by text through a
// test-only overlay. Inherited source controls remain in its composed overlay (any
// ENVOY_TEST_GO_OVERLAY), the shipped migration file is never edited, and each text is a distinct
// build.
func buildReplacementBrokerFrom(t *testing.T, module, name, text string) string {
	t.Helper()
	root := module
	if root == "" {
		// The checkout's module, where cmdtest's go build reads the migration the overlay replaces:
		// under Bazel the working directory is the runfiles tree, whose path no build reads.
		root = testcheckout.In(t, filepath.Join("..", ".."))
	}
	dir := t.TempDir()
	source, err := filepath.Abs(filepath.Join(root, "internal", "cipher", "store", "migrations", name))
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(dir, name)
	if err := os.WriteFile(replacement, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay := struct{ Replace map[string]string }{Replace: map[string]string{}}
	if inherited := os.Getenv("ENVOY_TEST_GO_OVERLAY"); inherited != "" {
		data, err := os.ReadFile(inherited)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &overlay); err != nil {
			t.Fatal(err)
		}
	}
	if overlay.Replace == nil {
		overlay.Replace = map[string]string{}
	}
	overlay.Replace[source] = replacement
	data, err := json.Marshal(overlay)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	command := cmdtest.Command{
		Name: "broker-replacement-fixture", Flags: []string{"-overlay", path},
		Env: append(os.Environ(), "GOTOOLCHAIN=go1.27.3", "GOWORK=off"),
	}
	if module != "" {
		command.Dir, command.Target = module, "./cmd/cipherd"
	}
	return cmdtest.BuildCommand(t, command)
}
