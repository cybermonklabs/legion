//go:build multiprocess

package main

//ci:builds packages/envoy ./cmd/cipherd maintenanceBrokerFrom builds the tested head/control source with isolated real probe migrations
//ci:reads packages/envoy/internal/cipher/store/migrate.go maintenanceBrokerFrom uses the actual runner in every probe build
//ci:reads packages/envoy/internal/cipher/store/migrations/* maintenanceBrokerFrom copies the head's unchanged migrations before adding its isolated probes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	runnerSourceVersion = 20261206000000
	runnerIndexVersion  = 20261206000001
)

var maintenanceBrokers sync.Map

// maintenanceBrokerFrom adds migrations to a private source copy. The executable's
// migrate command, runner and pool are unmodified production code. The long
// fixture spends 305 seconds evaluating an index expression, not waiting on a
// lock_timeout (whose 300-second bound would otherwise end the held build).
func maintenanceBrokerFrom(t *testing.T, module string, long bool) string {
	t.Helper()
	entry, _ := maintenanceBrokers.LoadOrStore(fmt.Sprintf("%s:%t", module, long), &struct {
		sync.Once
		binary string
	}{})
	build := entry.(*struct {
		sync.Once
		binary string
	})
	build.Do(func() {
		source := cmdtest.TempDir(t, "broker-maintenance-source-")
		if err := os.CopyFS(source, os.DirFS(module)); err != nil {
			t.Fatal(err)
		}
		expression := "id"
		if long {
			expression = "maintenance_probe_slow(id)"
		}
		sql := fmt.Sprintf(`create table maintenance_probe_source(id integer);
insert into maintenance_probe_source values(1);
create table maintenance_probe_lock_at_record(pid integer not null);
create function maintenance_probe_slow(integer) returns integer language plpgsql immutable as $probe$ begin perform pg_sleep(305); return $1; end $probe$;
create function maintenance_probe_record() returns trigger language plpgsql as $probe$
begin
  if new.version=%d then
    if not exists(select from pg_locks where locktype='advisory' and pid=pg_backend_pid() and granted
      and classid::bigint=((hashtextextended('cipher-migration-runner:',0)>>32)&4294967295)
      and objid::bigint=(hashtextextended('cipher-migration-runner:',0)&4294967295) and objsubid=1) then
      raise exception 'runner released its session class before recording the concurrent build';
    end if;
    insert into maintenance_probe_lock_at_record values(pg_backend_pid());
  end if;
  return new;
end $probe$;
create trigger maintenance_probe_record before insert on broker_schema_migrations for each row execute function maintenance_probe_record();`, runnerIndexVersion)
		files := map[string]string{
			fmt.Sprintf("%d_probe_source.up.sql", runnerSourceVersion): sql,
			fmt.Sprintf("%d_probe_index.up.sql", runnerIndexVersion):   "-- pgmigrate:non-transactional\ncreate index concurrently if not exists maintenance_probe_index on maintenance_probe_source (" + expression + ")",
		}
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(source, "internal/cipher/store/migrations", name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		build.binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: fmt.Sprintf("broker-maintenance-long-%t", long), Dir: source, Target: "./cmd/cipherd", Env: append(os.Environ(), "GOWORK=off")})
	})
	if build.binary == "" {
		t.Fatal("maintenance broker build is incomplete")
	}
	return build.binary
}

func runnerDSN(t *testing.T, dsn, app string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("test database URL does not parse")
	}
	return testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "application_name="+app)
}

func prepareMaintenance(t *testing.T, binary string) (string, approvalFixture, *pgx.Conn) {
	t.Helper()
	dsn := storetest.URL(t)
	f := newApprovalFixture(t)
	f.binary = binary
	boot := f.start(t, dsn, "http://127.0.0.1:0", f.signInEnv()...)
	boot.Terminate(t)
	if err := boot.AwaitExit(t); err != nil {
		t.Fatal(err)
	}
	db := connectToBroker(t, dsn)
	var source, index int
	if err := db.QueryRow(testwait.Context(t), "select count(*) filter(where version=$1),count(*) filter(where version=$2) from broker_schema_migrations", int64(runnerSourceVersion), int64(runnerIndexVersion)).Scan(&source, &index); err != nil || source != 1 || index != 0 {
		t.Fatalf("serving prefix source=%d index=%d: %v", source, index, err)
	}
	return dsn, f, db
}

func startExplicitRunner(t *testing.T, binary, dsn, app string) *cmdtest.Process {
	t.Helper()
	return cmdtest.Start(t, app, migrationCommand(t, binary, runnerDSN(t, dsn, app), migrateCommand))
}

func awaitIndexBuilder(t *testing.T, db *pgx.Conn, app string) int32 {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, "actual CREATE INDEX CONCURRENTLY from "+app, func() (int32, bool) {
		var pid int32
		if err := db.QueryRow(ctx, `select coalesce((select pid from pg_stat_activity where datname=current_database() and application_name=$1 and state='active' and query like '%create index concurrently%maintenance_probe_index%'),0)`, app).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
}

func assertRunnerClass(t *testing.T, db *pgx.Conn, pid int32) {
	t.Helper()
	var runner, boot int
	if err := db.QueryRow(testwait.Context(t), `select
		count(*) filter(where classid::bigint=((hashtextextended('cipher-migration-runner:',0)>>32)&4294967295) and objid::bigint=(hashtextextended('cipher-migration-runner:',0)&4294967295)),
		count(*) filter(where classid=0 and objid=8330001)
		from pg_locks where locktype='advisory' and pid=$1 and granted`, pid).Scan(&runner, &boot); err != nil || runner != 1 || boot != 0 {
		t.Fatalf("builder %d session classes runner=%d old-boot=%d: %v", pid, runner, boot, err)
	}
}

// This observes two completed try statements with a different query_start, not
// an inferred sleep or a log alone. At each idle reading there is no transaction,
// snapshot or advisory waiter; any build/drop by B is an immediate failure.
func awaitIdleRunnerRetries(t *testing.T, db *pgx.Conn, app string, evidence ...*auditEvidence) int32 {
	t.Helper()
	ctx := testwait.Context(t)
	var e *auditEvidence
	if len(evidence) > 0 {
		e = evidence[0]
	}
	var first time.Time
	return testwait.Until(t, "two idle session-class retries from "+app, func() (int32, bool) {
		var pid int32
		var state, query string
		var started time.Time
		var idle, waiter bool
		err := db.QueryRow(ctx, `select pid,state,query,query_start,xact_start is null and backend_xmin is null,
			exists(select from pg_locks l where l.pid=a.pid and l.locktype='advisory' and not l.granted)
			from pg_stat_activity a where datname=current_database() and application_name=$1 limit 1`, app).Scan(&pid, &state, &query, &started, &idle, &waiter)
		if err == pgx.ErrNoRows {
			return 0, false
		}
		if err != nil {
			t.Fatal(err)
		}
		if waiter {
			runtimeAssertion(t, e, "migration-runner-idle", false, "no PostgreSQL advisory waiter", map[string]any{"pid": pid, "advisory_waiter": true})
			return -1, true
		}
		if strings.Contains(query, "drop index concurrently") || strings.Contains(query, "create index concurrently") {
			runtimeAssertion(t, e, "migration-runner-exclusion", false, "no build or invalid-index drop while A holds its class", map[string]any{"pid": pid, "started_build_or_drop": true})
			return -1, true
		}
		if state != "idle" || !strings.HasPrefix(query, "select pg_try_advisory_lock(") {
			return pid, false
		}
		if !idle {
			runtimeAssertion(t, e, "migration-runner-idle", false, "no transaction or snapshot between tries", map[string]any{"pid": pid, "state": state, "idle_without_snapshot": idle})
			return -1, true
		}
		if first.IsZero() {
			first = started
			return pid, false
		}
		return pid, started.After(first)
	})
}

func requireRunnerExit(t *testing.T, p *cmdtest.Process, want int) {
	t.Helper()
	p.WaitExit(t, "explicit migrate command")
	if code := p.Cmd.ProcessState.ExitCode(); code != want {
		t.Fatalf("migrate exit=%d want %d:\n%s", code, want, p.Output.String())
	}
}

func runTwoMigrationCommands(t *testing.T, binary string, e *auditEvidence) {
	t.Helper()
	dsn, _, db := prepareMaintenance(t, binary)
	ctx := testwait.Context(t)
	writer, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close(context.Background())
	tx, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "update maintenance_probe_source set id=id"); err != nil {
		t.Fatal(err)
	}
	a := startExplicitRunner(t, binary, dsn, "maintenance-runner-a")
	pid := awaitIndexBuilder(t, db, "maintenance-runner-a")
	testwait.Until(t, "A's in-progress INVALID index", func() (uint32, bool) {
		var oid uint32
		if err := db.QueryRow(ctx, `select coalesce((select indexrelid from pg_index where indexrelid=to_regclass('maintenance_probe_index') and not indisvalid),0)`).Scan(&oid); err != nil {
			t.Fatal(err)
		}
		return oid, oid != 0
	})
	assertRunnerClass(t, db, pid)
	var before uint32
	if err := db.QueryRow(ctx, "select 'maintenance_probe_index'::regclass::oid").Scan(&before); err != nil {
		t.Fatal(err)
	}
	b := startExplicitRunner(t, binary, dsn, "maintenance-runner-cancelled")
	waitingPID := awaitIdleRunnerRetries(t, db, "maintenance-runner-cancelled", e)
	if waitingPID < 0 {
		return
	}
	b.Terminate(t)
	requireRunnerExit(t, b, 1)
	testwait.Until(t, "cancelled B backend to end", func() (bool, bool) {
		var exists bool
		if err := db.QueryRow(ctx, "select exists(select from pg_stat_activity where pid=$1)", waitingPID).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		return exists, !exists
	})
	var after uint32
	var recorded int
	if err := db.QueryRow(ctx, "select 'maintenance_probe_index'::regclass::oid,(select count(*) from broker_schema_migrations where version=$1)", int64(runnerIndexVersion)).Scan(&after, &recorded); err != nil || before != after || recorded != 0 {
		t.Fatalf("B changed A's index oid %d -> %d or recorded build=%d: %v", before, after, recorded, err)
	}
	b = startExplicitRunner(t, binary, dsn, "maintenance-runner-b")
	if awaitIdleRunnerRetries(t, db, "maintenance-runner-b", e) < 0 {
		return
	}
	assertRunnerClass(t, db, pid)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireRunnerExit(t, a, 0)
	requireRunnerExit(t, b, 0)
	var proofs int
	if err := db.QueryRow(ctx, "select count(*) from maintenance_probe_lock_at_record where pid=$1", pid).Scan(&proofs); err != nil || proofs != 1 {
		t.Fatalf("A's class held through version record proofs=%d: %v", proofs, err)
	}
	if err := db.QueryRow(ctx, "select count(*) from broker_schema_migrations where version=$1", int64(runnerIndexVersion)).Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("concurrent version recorded %d times: %v", recorded, err)
	}
	runtimeAssertion(t, e, "migration-runner-idle", true, "two completed idle retries, no open transaction/snapshot/advisory waiter", map[string]any{"cancelled_waiter_pid": waitingPID})
	runtimeAssertion(t, e, "migration-runner-exclusion", true, "A keeps its class through the build and version record; B starts only after release and cancellation writes nothing", map[string]any{"builder_pid": pid, "record_proofs": proofs, "version_records": recorded, "index_oid_unchanged": before == after})
}

// previousBrokerIdentity reads the image and digest the build recorded beside the previous
// serving broker it extracted (audit-check.sh build's previous/manifest.json).
func previousBrokerIdentity(t *testing.T, broker string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(broker), "manifest.json"))
	if err != nil {
		t.Fatalf("read the previous broker's manifest: %v", err)
	}
	var manifest struct {
		Image, Platform string
		Binary          struct{ Path, Sha256 string }
	}
	if err := json.Unmarshal(raw, &manifest); err != nil || manifest.Binary.Path != broker {
		t.Fatalf("the previous broker's manifest names %q, want %q: %v", manifest.Binary.Path, broker, err)
	}
	return map[string]any{"image": manifest.Image, "platform": manifest.Platform, "binary_sha256": manifest.Binary.Sha256}
}

// runLongConcurrentBuild starts the head's explicit migrate command on a concurrent build of more
// than 300 seconds, then boots oldBroker, the previous serving binary, and requires it to serve
// health and an authenticated route within its 300-second startup bound while the build runs.
func runLongConcurrentBuild(t *testing.T, binary, oldBroker string, oldIdentity map[string]any, e *auditEvidence) {
	t.Helper()
	dsn, f, db := prepareMaintenance(t, binary)
	a := startExplicitRunner(t, binary, dsn, "maintenance-long-runner")
	pid := awaitIndexBuilder(t, db, "maintenance-long-runner")
	started := time.Now()
	if e == nil {
		assertRunnerClass(t, db, pid)
	}
	f.binary = oldBroker
	oldStarted := time.Now()
	old := startBroker(t, brokerOptions{Binary: f.binary, NoWaitForListening: true, Env: append(f.baseEnv(dsn, "http://127.0.0.1:0"), f.signInEnv()...)})
	listening := false
	auditWait(300*time.Second, func() bool {
		if len(recordsWith(old.Log(), "broker listening", nil)) > 0 {
			listening = true
			return true
		}
		select {
		case <-old.Exited:
			return true
		default:
			return false
		}
	})
	bootDuration := time.Since(oldStarted)
	if !listening || bootDuration >= 300*time.Second {
		var active bool
		if err := db.QueryRow(testwait.Context(t), "select exists(select from pg_stat_activity where pid=$1 and state='active' and query like '%create index concurrently%')", pid).Scan(&active); err != nil {
			t.Fatal(err)
		}
		runtimeAssertion(t, e, "old-boot-during-index", false, "previous broker serves within 300 seconds while the real concurrent build stays active", map[string]any{"old_broker": oldIdentity, "old_listening": listening, "boot_seconds": bootDuration.Seconds(), "builder_active": active, "builder_pid": pid})
		return
	}
	old.AwaitListening(t)
	if status, body := mustRequest(t, old.Addr, "/healthz"); status != http.StatusOK {
		t.Fatalf("old health during build=%d %s", status, body)
	}
	pods := podBroker{t: t, base: "http://" + old.Addr, issuer: f.issuer, key: f.podKey, audience: approvalPodAudience}
	launcher := pods.logIn(approvalLauncherService, approvalLauncherAccount)
	pod := pods.enroll(launcher, "old-serving-during-build", approvalPodAccount, "")
	if reply := pods.ask(pod, approvalSecretName); reply.State != "pending" {
		t.Fatalf("old authenticated request during build=%+v", reply)
	}
	if delay := 301*time.Second - time.Since(started); delay > 0 {
		select {
		case <-time.After(delay):
		case <-a.Exited:
			t.Fatalf("concurrent builder exited before >300-second observation: %v\n%s", a.Cmd.ProcessState, a.Output.String())
		}
	}
	var active bool
	if err := db.QueryRow(testwait.Context(t), "select exists(select from pg_stat_activity where pid=$1 and state='active' and query like '%create index concurrently%')", pid).Scan(&active); err != nil || !active {
		t.Fatalf("actual concurrent build did not remain active beyond 300s: %t,%v", active, err)
	}
	assertRunnerClass(t, db, pid)
	requireRunnerExit(t, a, 0)
	runtimeAssertion(t, e, "old-boot-during-index", true, "previous broker health and authenticated routes work within 300 seconds while concurrent build remains active beyond 300 seconds", map[string]any{"old_broker": oldIdentity, "boot_seconds": bootDuration.Seconds(), "builder_pid": pid, "build_seconds": time.Since(started).Seconds(), "active_after_300s": active})
}

func runInterruptedBuildRepair(t *testing.T, binary string) {
	t.Helper()
	dsn, _, db := prepareMaintenance(t, binary)
	ctx := testwait.Context(t)
	writer, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close(context.Background())
	tx, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "update maintenance_probe_source set id=id"); err != nil {
		t.Fatal(err)
	}
	first := startExplicitRunner(t, binary, dsn, "maintenance-interrupted")
	awaitIndexBuilder(t, db, "maintenance-interrupted")
	testwait.Until(t, "the interrupted command's actual INVALID index", func() (bool, bool) {
		var invalid bool
		if err := db.QueryRow(ctx, "select exists(select from pg_index where indexrelid=to_regclass('maintenance_probe_index') and not indisvalid)").Scan(&invalid); err != nil {
			t.Fatal(err)
		}
		return invalid, invalid
	})
	first.Terminate(t)
	requireRunnerExit(t, first, 1)
	var recorded int
	var valid bool
	if err := db.QueryRow(ctx, "select (select count(*) from broker_schema_migrations where version=$1),indisvalid from pg_index where indexrelid='maintenance_probe_index'::regclass", int64(runnerIndexVersion)).Scan(&recorded, &valid); err != nil || recorded != 0 || valid {
		t.Fatalf("interrupted build recorded=%d valid=%t: %v", recorded, valid, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	second := startExplicitRunner(t, binary, dsn, "maintenance-repair")
	requireRunnerExit(t, second, 0)
	if err := db.QueryRow(ctx, "select (select count(*) from broker_schema_migrations where version=$1),indisvalid from pg_index where indexrelid='maintenance_probe_index'::regclass", int64(runnerIndexVersion)).Scan(&recorded, &valid); err != nil || recorded != 1 || !valid {
		t.Fatalf("repaired build recorded=%d valid=%t: %v", recorded, valid, err)
	}
}
