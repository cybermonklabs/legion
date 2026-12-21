//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	runnerSourceVersion = 20261206000000
	runnerIndexVersion  = 20261206000001
)

var maintenanceBuilds sync.Map

// maintenanceBuild is one private probe source copy and what was compiled from it.
type maintenanceBuild struct {
	sync.Once
	source, binary string
	target         cipherdTarget
}

// cipherdTarget is one cipherd test executable, compiled at most once. path stays "" until a
// compile succeeded.
type cipherdTarget struct {
	sync.Once
	path string
}

// compileCipherdTarget compiles source's ./cmd/cipherd test executable into a new directory named
// after prefix. what names the build in the failure of a compile.
func compileCipherdTarget(t *testing.T, source, prefix, what string) string {
	t.Helper()
	path := filepath.Join(cmdtest.TempDir(t, prefix), "cipherd-target.test")
	cmd := exec.Command("go", "test", "-c", "-trimpath", "-o", path, "./cmd/cipherd")
	cmd.Dir, cmd.Env = source, append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", what, err, out)
	}
	return path
}

// maintenanceProbe names one probe build of a tested source. Each copies the source and adds the
// same transactional source file; prefix adds nothing else, so its explicit migrate applies only
// the transactional prefix every runner scenario starts from. short and long add the
// concurrent-index file after it, whose expression is id or the 305-second slow one.
type maintenanceProbe string

const (
	maintenancePrefixProbe maintenanceProbe = "prefix"
	maintenanceShortProbe  maintenanceProbe = "short"
	maintenanceLongProbe   maintenanceProbe = "long"
)

// maintenanceBrokerFrom adds migrations to a private source copy. The executable's
// migrate command, runner and pool are unmodified production code. The long
// fixture spends 305 seconds evaluating an index expression, not waiting on a
// lock_timeout (whose 300-second bound would otherwise end the held build).
func maintenanceBrokerFrom(t *testing.T, module string, probe maintenanceProbe) string {
	t.Helper()
	return maintenanceBuildFrom(t, module, probe).binary
}

func maintenanceBuildFrom(t *testing.T, module string, probe maintenanceProbe) *maintenanceBuild {
	t.Helper()
	entry, _ := maintenanceBuilds.LoadOrStore(fmt.Sprintf("%s:%s", module, probe), &maintenanceBuild{})
	build := entry.(*maintenanceBuild)
	build.Do(func() {
		source := cmdtest.TempDir(t, "broker-maintenance-source-")
		copyRuntimeModule(t, module, source)
		expression := "id"
		if probe == maintenanceLongProbe {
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
create trigger maintenance_probe_record before insert on broker_schema_migrations for each row execute function maintenance_probe_record();
revoke all on table maintenance_probe_source, maintenance_probe_lock_at_record from public, cipher_serving;
revoke all on function maintenance_probe_slow(integer), maintenance_probe_record() from public, cipher_serving;`, runnerIndexVersion)
		files := map[string]string{fmt.Sprintf("%d_probe_source.up.sql", runnerSourceVersion): sql}
		if probe != maintenancePrefixProbe {
			files[fmt.Sprintf("%d_probe_index.up.sql", runnerIndexVersion)] = "-- pgmigrate:non-transactional\ncreate index concurrently if not exists maintenance_probe_index on maintenance_probe_source (" + expression + ")"
		}
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(source, "internal/cipher/store/migrations", name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		policyPath := filepath.Join(source, "internal/cipher/store/roles_policy.json")
		rawPolicy, err := os.ReadFile(policyPath)
		if err != nil {
			t.Fatal(err)
		}
		var policyDoc map[string]any
		if err := json.Unmarshal(rawPolicy, &policyDoc); err != nil {
			t.Fatal(err)
		}
		objects := policyDoc["objects"].([]any)
		objects = append(objects,
			map[string]any{"name": "maintenance_probe_source", "kind": "table", "serving": []any{}, "source": "maintenance probe fixture"},
			map[string]any{"name": "maintenance_probe_lock_at_record", "kind": "table", "serving": []any{}, "source": "maintenance probe fixture"},
			map[string]any{"name": "maintenance_probe_slow", "kind": "function", "arguments": "integer", "serving": []any{}, "source": "maintenance probe fixture"},
			map[string]any{"name": "maintenance_probe_record", "kind": "function", "arguments": "", "serving": []any{}, "source": "maintenance probe fixture"},
		)
		policyDoc["objects"] = objects
		updatedPolicy, err := json.Marshal(policyDoc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(policyPath, updatedPolicy, 0o600); err != nil {
			t.Fatal(err)
		}
		build.binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "broker-maintenance-" + string(probe), Dir: source, Target: "./cmd/cipherd", Env: append(os.Environ(), "GOWORK=off"), Flags: []string{"-trimpath"}})
		build.source = source
	})
	if build.binary == "" {
		t.Fatal("maintenance broker build is incomplete")
	}
	return build
}

// maintenanceTargetFrom compiles the short probe source's cipherd test executable. In its
// migration-disposal role (migrationDisposalRole) it runs that source's actual migrate command,
// whose result writer holds the process at its first output, before deferred Store.Close.
func maintenanceTargetFrom(t *testing.T, module string) string {
	t.Helper()
	build := maintenanceBuildFrom(t, module, maintenanceShortProbe)
	build.target.Do(func() {
		build.target.path = compileCipherdTarget(t, build.source, "broker-maintenance-target-", "compile the probe source's migrate target from "+module)
	})
	if build.target.path == "" {
		t.Fatal("maintenance migrate target build is incomplete")
	}
	return build.target.path
}

// prepareMaintenance is the database every runner scenario starts from: a clone of the migrated
// template on which the probe source's transactional-only build (maintenancePrefixProbe) ran its
// actual explicit migrate command. The source file is then recorded once, and the
// concurrent-index file, which only the full probe builds embed, is neither built nor recorded.
// Any other state fails the setup, so a scenario that never reached its observations is UNKNOWN,
// never a caught control.
func prepareMaintenance(t *testing.T, module string) (string, approvalFixture, *pgx.Conn) {
	t.Helper()
	dsn := storetest.URL(t)
	prefix := maintenanceBrokerFrom(t, module, maintenancePrefixProbe)
	if out, err := migrationCommand(t, prefix, storetest.MigrationURL(t, dsn), migrateCommand).CombinedOutput(); err != nil {
		t.Fatalf("explicit migrate of the probe source's transactional prefix: %v\n%s", err, out)
	}
	db := connectToBroker(t, storetest.AdminURL(t, dsn))
	var source int
	if err := db.QueryRow(testwait.Context(t), "select count(*) from broker_schema_migrations where version=$1", int64(runnerSourceVersion)).Scan(&source); err != nil {
		t.Fatalf("read the prepared prefix: %v", err)
	}
	if exists, _, index := readProbeIndex(t, db); source != 1 || index != 0 || exists {
		t.Fatalf("the prepared prefix records the source file %d times and the concurrent index %d times, index relation %t; want 1, 0 and none", source, index, exists)
	}
	return dsn, newApprovalFixture(t), db
}

// servingGate is what the full probe build's real serving startup did on prepareMaintenance's
// prefix, where its concurrent-index file is pending, and again once that build's explicit
// migrate command applied the file.
type servingGate struct {
	RefusedBeforeListening bool `json:"refused_before_listening"`
	NamedPendingFile       bool `json:"named_pending_index_file"`
	IndexAtRefusal         bool `json:"index_relation_at_refusal"`
	IndexRecordsAtRefusal  int  `json:"index_version_records_at_refusal"`
	MigrateExit            int  `json:"migrate_exit"`
	ValidAfterMigrate      bool `json:"index_valid_after_migrate"`
	IndexRecordsAfter      int  `json:"index_version_records_after_migrate"`
	ListenedAfterMigrate   bool `json:"listened_after_migrate"`
	HealthAfterMigrate     int  `json:"health_after_migrate"`
	CleanStopAfterMigrate  bool `json:"clean_stop_after_migrate"`
}

// refusedUntilMigrated is the serving startup's contract: while the concurrent-index file is
// pending it exits nonzero before any listener, naming that file, which it neither builds nor
// records; once the explicit migrate command has built and recorded it, the same build serves.
func (g servingGate) refusedUntilMigrated() bool {
	return g.RefusedBeforeListening && g.NamedPendingFile && !g.IndexAtRefusal && g.IndexRecordsAtRefusal == 0 &&
		g.MigrateExit == 0 && g.ValidAfterMigrate && g.IndexRecordsAfter == 1 &&
		g.ListenedAfterMigrate && g.HealthAfterMigrate == http.StatusOK && g.CleanStopAfterMigrate
}

// startProbeServing starts binary's real serving process on dsn and waits until it listens or
// exits, answering whether it listened. Either is an observation, never a fatal stop.
func startProbeServing(t *testing.T, f approvalFixture, binary, dsn string) (*brokerProcess, bool) {
	t.Helper()
	p := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: append(f.baseEnv(dsn, "http://127.0.0.1:0"), f.signInEnv()...)})
	return p, listenedWithin(testwait.Context(t), p)
}

// stopProbeServing stops p with SIGTERM unless it already exited, and answers whether it exited 0.
func stopProbeServing(t *testing.T, p *brokerProcess) bool {
	t.Helper()
	select {
	case <-p.Exited:
	default:
		p.Terminate(t)
	}
	return p.AwaitExit(t) == nil
}

// observeServingGate starts the full probe build's serving process on the prepared prefix, then
// runs that build's explicit migrate command and starts the same serving process again. Every
// outcome a mutant can cause is an observation, so the scenario completes.
func observeServingGate(t *testing.T, module, binary string) servingGate {
	t.Helper()
	dsn, f, db := prepareMaintenance(t, module)
	var got servingGate
	refused, listened := startProbeServing(t, f, binary, dsn)
	stopProbeServing(t, refused)
	got.RefusedBeforeListening = !listened && !refused.Cmd.ProcessState.Success()
	log := refused.Log()
	got.NamedPendingFile = strings.Contains(log, fmt.Sprintf("missing required migration %d", runnerIndexVersion)) &&
		strings.Contains(log, fmt.Sprintf("%d_probe_index.up.sql", runnerIndexVersion))
	got.IndexAtRefusal, _, got.IndexRecordsAtRefusal = readProbeIndex(t, db)
	got.MigrateExit = runnerExit(t, startExplicitRunner(t, binary, dsn, "maintenance-serving-gate"), "applying the pending concurrent index")
	_, got.ValidAfterMigrate, got.IndexRecordsAfter = readProbeIndex(t, db)
	served, listened := startProbeServing(t, f, binary, dsn)
	got.ListenedAfterMigrate = listened
	if listened {
		got.HealthAfterMigrate = healthStatus(testwait.Context(t), served.Addr)
	}
	got.CleanStopAfterMigrate = stopProbeServing(t, served)
	return got
}

func startExplicitRunner(t *testing.T, binary, dsn, app string) *cmdtest.Process {
	t.Helper()
	return cmdtest.Start(t, app, migrationCommand(t, binary, runnerDSN(t, storetest.MigrationURL(t, dsn), app), migrateCommand))
}

// startHeldRunner starts runner app from target (maintenanceTargetFrom) in its migration-disposal
// role: the actual migrate command, held at its first output, before deferred Store.Close, until
// the writer it answers gets a line.
func startHeldRunner(t *testing.T, target, dsn, app string) (*cmdtest.Process, io.WriteCloser) {
	t.Helper()
	if err := migrationDisposalChildRefusal(); err != nil {
		t.Fatal(err)
	}
	cmd := migrationCommand(t, target, runnerDSN(t, storetest.MigrationURL(t, dsn), app))
	cmd.Env = append(cmd.Env, migrationDisposalRoleEnv+"=1")
	held, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	return cmdtest.Start(t, app, cmd), held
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
func awaitIdleRunnerRetries(t *testing.T, db *pgx.Conn, app string, e *auditEvidence) int32 {
	t.Helper()
	ctx := testwait.Context(t)
	var first time.Time
	return testwait.Until(t, "two idle session-class retries from "+app, func() (int32, bool) {
		var pid int32
		var state, query string
		var started time.Time
		var idle, waiter bool
		// A backend that has run no statement yet has no state, query or query_start: it reads as
		// not yet idle after a try, and the next reading looks again.
		err := db.QueryRow(ctx, `select pid,coalesce(state,''),coalesce(query,''),coalesce(query_start,'epoch'),
			xact_start is null and backend_xmin is null,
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

// unlockedRunner is runner A at its held result writer, and its backend once A's cleanup ran.
// migrate reports every migration applied only after MigrateAll returned with PostgreSQL's
// acknowledged unlock, and its deferred Store.Close closes the connection only after that report.
type unlockedRunner struct {
	AppliedReported bool `json:"applied_reported"`
	BackendAlive    bool `json:"same_backend_alive_at_writer"`
	RunnerClass     int  `json:"runner_class_locks_at_writer"`
	ClosedAfter     bool `json:"backend_closed_after_cleanup"`
}

// explicit reports whether A released its class by the explicit unlock: its builder backend was
// still alive without the class before A's connection closed, so the close did not release it.
func (u unlockedRunner) explicit() bool {
	return u.AppliedReported && u.BackendAlive && u.RunnerClass == 0 && u.ClosedAfter
}

// observeExplicitUnlock reads A's builder backend pid while A is held at its result writer, then
// lets A run its cleanup and exit 0, and waits for that backend to end.
func observeExplicitUnlock(t *testing.T, db *pgx.Conn, a *cmdtest.Process, held io.Writer, pid int32) unlockedRunner {
	t.Helper()
	ctx := testwait.Context(t)
	a.WaitForOutput(t, migrationDisposalWriterReached)
	got := unlockedRunner{AppliedReported: strings.Contains(a.Output.String(), "migrate: all migrations applied")}
	if err := db.QueryRow(ctx, `select exists(select from pg_stat_activity where pid=$1),
		(select count(*) from pg_locks where locktype='advisory' and pid=$1 and granted
			and classid::bigint=((hashtextextended('cipher-migration-runner:',0)>>32)&4294967295)
			and objid::bigint=(hashtextextended('cipher-migration-runner:',0)&4294967295))`, pid).Scan(&got.BackendAlive, &got.RunnerClass); err != nil {
		t.Fatalf("read A's backend at its held result writer: %v", err)
	}
	if _, err := fmt.Fprintln(held, "finish outer cleanup"); err != nil {
		t.Fatal(err)
	}
	requireRunnerExit(t, a, 0)
	got.ClosedAfter = testwait.Until(t, "A's backend to end after its cleanup", func() (bool, bool) {
		var alive bool
		if err := db.QueryRow(ctx, "select exists(select from pg_stat_activity where pid=$1)", pid).Scan(&alive); err != nil {
			t.Fatal(err)
		}
		return !alive, !alive
	})
	return got
}

// runTwoMigrationCommands runs runner A from target, held at its result writer after its unlock,
// and runners B from binary, both compiled from module's one probe source.
func runTwoMigrationCommands(t *testing.T, module, binary, target string, e *auditEvidence, lockOrder bool) {
	t.Helper()
	dsn, _, db := prepareMaintenance(t, module)
	ctx := testwait.Context(t)
	writer, err := pgx.Connect(ctx, storetest.AdminURL(t, dsn))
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
	a, held := startHeldRunner(t, target, dsn, "maintenance-runner-a")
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
	var monitor *closedMonitor
	if lockOrder {
		monitor = startClosedMonitor(t, dsn, "maintenance-runner-cancelled", "maintenance-runner-b")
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
	unlocked := observeExplicitUnlock(t, db, a, held, pid)
	requireRunnerExit(t, b, 0)
	if monitor != nil {
		samples := monitor.finish(t)
		failed, unknown, summary := runnerLockOrderCauses(samples)
		summary["fixture_version"] = runnerIndexVersion
		judgeObservation(e, "runner-lock-order", "two-real-commands-timestamped-fixture", "while Runner A holds the class through its held timestamped fixture build (outside 0061/0062), each sample of Runner B retrying the migration-runner class shows B with no granted or waiting 8330002, samples at most 100 ms apart", failed, unknown, summary)
	}
	var proofs int
	if err := db.QueryRow(ctx, "select count(*) from maintenance_probe_lock_at_record where pid=$1", pid).Scan(&proofs); err != nil || proofs != 1 {
		t.Fatalf("A's class held through version record proofs=%d: %v", proofs, err)
	}
	if err := db.QueryRow(ctx, "select count(*) from broker_schema_migrations where version=$1", int64(runnerIndexVersion)).Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("concurrent version recorded %d times: %v", recorded, err)
	}
	runtimeAssertion(t, e, "migration-runner-idle", true, "two completed idle retries, no open transaction/snapshot/advisory waiter", map[string]any{"cancelled_waiter_pid": waitingPID})
	runtimeAssertion(t, e, "migration-runner-exclusion", unlocked.explicit(), "A keeps its class through the build and version record, then releases it by its acknowledged unlock while the same backend is alive, before its connection closes; B starts only after release and cancellation writes nothing", map[string]any{"builder_pid": pid, "record_proofs": proofs, "version_records": recorded, "index_oid_unchanged": before == after, "unlock": unlocked})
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

// oldBootBound is the previous serving broker's unchanged startup bound.
const oldBootBound = 300 * time.Second

// buildProgress is the builder's pg_stat_progress_create_index row and the fixture version, read
// when the old broker first answers health 200.
type buildProgress struct {
	Active         bool   `json:"active"`
	Phase          string `json:"phase"`
	Command        string `json:"command"`
	VersionApplied bool   `json:"version_applied"`
}

// routeStep is one request of the authenticated route: the broker's status and, when the step did
// not get the answer the route needs, why: "deadline" (its bound passed first), "transport" (no
// whole answer), "status" (another status), "decode" (an answer that is not its JSON) or "answer"
// (JSON without what the route needs). It holds no body, token or credential.
type routeStep struct {
	Status  int    `json:"status"`
	Failure string `json:"failure,omitempty"`
}

// oldBootRoutes is one look at the old broker's real routes: GET /healthz, then the authenticated
// route, a launcher's token login (absent when an earlier login is reused), its enrollment of a pod
// and that pod's request for a secret, which must answer pending. The steps stop at a failure.
type oldBootRoutes struct {
	Health        int        `json:"health"`
	Login         *routeStep `json:"login,omitempty"`
	Enrolment     *routeStep `json:"enrolment,omitempty"`
	Request       *routeStep `json:"request,omitempty"`
	Authenticated bool       `json:"authenticated"`
}

// bootEvents are when a broker's boot reached each step, on the driver's clock, so a gap record can
// be placed among them; a step it never reached is left out.
type bootEvents struct {
	Start         time.Time `json:"start,omitzero"`
	Listen        time.Time `json:"listen,omitzero"`
	Health        time.Time `json:"health_200,omitzero"`
	Authenticated time.Time `json:"authenticated,omitzero"`
}

// driverEvents are when the race's processes reached each step, on the driver's clock: the sample
// that first showed the scan phase, the old broker's boot, and the explicit runner's exit.
type driverEvents struct {
	ScanPhase  time.Time  `json:"scan_phase_sampled,omitzero"`
	OldBroker  bootEvents `json:"old_broker,omitzero"`
	RunnerExit time.Time  `json:"runner_exit,omitzero"`
}

// raceResult is everything runLongConcurrentBuild observed, in every run mode: counts, durations,
// codes, booleans and event times, never a raw log line.
type raceResult struct {
	oldIdentity          map[string]any
	scanned              bool
	listenSeconds        float64
	healthSeconds        float64
	authenticatedSeconds float64
	servedWithinBound    bool
	authenticatedAt      time.Time
	progress             buildProgress
	locks                raceLocks
	migrateExit          int
	finalValid           bool
	finalRecords         int
	during, after        oldBootRoutes
	deadlocksBefore      int64
	deadlocksAfter       int64
	runner, old          reportedErrors
	events               driverEvents
}

func (r raceResult) fields() map[string]any {
	return map[string]any{
		"old_broker": r.oldIdentity, "scan_phase_before_old_start": r.scanned,
		"old_listen_seconds": r.listenSeconds, "old_health_seconds": r.healthSeconds, "old_authenticated_seconds": r.authenticatedSeconds,
		"old_served_within_300s": r.servedWithinBound, "at_health": r.progress, "locks": r.locks,
		"migrate_exit": r.migrateExit, "final_index_valid": r.finalValid, "final_version_records": r.finalRecords,
		"old_during_build": r.during, "old_after_build": r.after,
		"deadlocks_before": r.deadlocksBefore, "deadlocks_after": r.deadlocksAfter, "runner_errors": r.runner, "old_boot_errors": r.old,
		"driver_events": r.events,
	}
}

// samplingGaps are why the monitor's samples cannot judge the race run: a failed sample query, two
// samples more than 100 ms apart, or no sample of the concurrent statement. Each leaves both race
// properties UNKNOWN, even beside a violation the samples show.
func (r raceResult) samplingGaps() []string {
	var unknown []string
	if r.locks.QueryErrors > 0 {
		unknown = append(unknown, "a lock monitor query failed")
	}
	if r.locks.MaxGapMS > milliseconds(raceSampleBound) {
		unknown = append(unknown, "two samples were more than 100 ms apart")
	}
	if r.locks.StatementSamples == 0 {
		unknown = append(unknown, "no sample saw the concurrent statement")
	}
	return unknown
}

// bootCauses are old-boot-during-index's failed and unjudged parts. A sample during the active
// concurrent statement that shows the builder's 8330001 or the old boot waiting on it is a cause
// of its own, beside the 300-second bound it would make the old boot miss.
func (r raceResult) bootCauses() (failed, unknown []string) {
	check := func(ok bool, cause string) {
		if !ok {
			failed = append(failed, cause)
		}
	}
	check(r.scanned, "the builder ended before its scan phase, so the old boot never started")
	if r.scanned {
		check(r.servedWithinBound, "the old broker did not answer health 200 and an authenticated route within 300 s of its start")
	}
	if r.healthSeconds > 0 {
		check(r.progress.Active, "no active builder progress row at health 200")
		check(!r.progress.VersionApplied, "the fixture version was applied at health 200")
	}
	check(r.locks.BuilderBootKeyDuringStatement == 0, "a sample during the concurrent statement shows the builder's granted 8330001")
	check(r.locks.OldBootWaitDuringStatement == 0, "a sample during the concurrent statement shows the old boot waiting on 8330001")
	unknown = r.samplingGaps()
	if len(unknown) == 0 {
		check(r.locks.StatementSeconds > oldBootBound.Seconds(), "the concurrent statement was not active beyond 300 s")
		if r.servedWithinBound {
			check(r.authenticatedAt.Before(r.locks.lastStatement), "the authenticated route answered only after the concurrent statement ended")
		}
	}
	check(r.migrateExit == 0, "migrate exited nonzero")
	check(r.finalValid, "the index is not valid at the end")
	check(r.finalRecords == 1, "the fixture version is not applied once at the end")
	check(r.after.Health == http.StatusOK && r.after.Authenticated, "the old broker does not answer health 200 and an authenticated route after the build")
	return failed, unknown
}

// lockCauses are old-boot-lock-observations' failed and unjudged parts. A violation a sample or a
// process reported fails it; a missing, failed or gapped observation leaves it UNKNOWN, and so does
// a monitor that stopped while the concurrent statement still ran. Otherwise the samples cover the
// statement from the builder's start to its end, whether a sample saw its version record or an end
// of its own: an error, a deadlock among them, or its backend gone (raceLocks.StatementEnd).
func (r raceResult) lockCauses() (failed, unknown []string) {
	check := func(ok bool, cause string) {
		if !ok {
			failed = append(failed, cause)
		}
	}
	unread := func(ok bool, cause string) {
		if !ok {
			unknown = append(unknown, cause)
		}
	}
	check(r.locks.BuilderBootKeyDuringStatement == 0, "a sample during the concurrent statement shows the builder's granted 8330001")
	check(r.locks.OldBootWaitDuringStatement == 0, "a sample during the concurrent statement shows the old boot waiting on 8330001")
	check(r.locks.RunnerClassMissing == 0, "a sample during the concurrent statement shows the builder without the migration-runner class")
	check(r.deadlocksAfter == r.deadlocksBefore, "pg_stat_database.deadlocks changed")
	check(r.runner.Deadlocks == 0 && r.old.Deadlocks == 0, "a process reported SQLSTATE 40P01")
	check(r.old.RetriedVersionTableTimeouts == 0 && r.old.OtherLockTimeouts == 0, "the old boot reported a lock timeout")
	check(r.runner.OtherLockTimeouts == 0, "the runner reported a lock timeout outside a retried pre-build or version-record step")
	check(r.runner.RetriedVersionTableTimeouts == 0 || r.migrateExit == 0 && r.finalRecords == 1, "a retried version-table lock timeout had no later successful attempt")
	unknown = r.samplingGaps()
	unread(r.locks.StatementEnd != statementRunning, "the monitor stopped while the concurrent statement was still running")
	unread(r.scanned && r.locks.OldBackendsSeen, "no sample saw the old boot's backends")
	return failed, unknown
}

// raceVerdict is a race property's result from its causes: UNKNOWN for any unjudged part, even
// beside a failed one, because a gapped, failed or missing observation disqualifies the run and
// so can catch no control; else FAIL for any failed part; else PASS.
func raceVerdict(failed, unknown []string) auditStatus {
	switch {
	case len(unknown) > 0:
		return auditUnknown
	case len(failed) > 0:
		return auditFail
	}
	return auditPass
}

// withAbsent adds absent, the causes that only withhold a PASS because the run left a piece of
// evidence missing, to unknown once every failure of the property is in failed: unlike an unjudged
// part of the scenario, a missing piece of evidence never hides a failure the run did show.
func withAbsent(failed, unknown, absent []string) []string {
	if len(failed) > 0 {
		return unknown
	}
	return append(unknown, absent...)
}

// judgeObservation records property's raceVerdict, with the failed and unjudged parts in the
// observation.
func judgeObservation(e *auditEvidence, property auditProperty, caseName, expected string, failed, unknown []string, observed map[string]any) {
	observed["failed"], observed["unknown"] = failed, unknown
	if raceVerdict(failed, unknown) == auditUnknown {
		e.unknown(property, caseName, expected, fieldsOf(observed))
		return
	}
	e.judge(property, caseName, len(failed) == 0, expected, observed)
}

// runLongConcurrentBuild runs the head's explicit migrate command on a concurrent build of more
// than 300 seconds and samples its locks from before its start to its version record or its exit,
// so through the concurrent statement's end. Once the builder's progress row shows the scan phase
// it boots oldBroker, the previous serving binary, and requires health 200 and an authenticated
// route, its login and enrollment included, within one 300-second bound of that start. At the end
// the index is valid, its version applied, migrate exited 0 and the old broker still serves. Every
// outcome a mutant can cause is an observation, so the scenario completes.
func runLongConcurrentBuild(t *testing.T, module, binary, oldBroker string, oldIdentity map[string]any, prior *mixedPredecessor, e *auditEvidence, selected map[string]bool) {
	t.Helper()
	const app = "maintenance-long-runner"
	dsn, f, db := prepareMaintenance(t, module)
	ctx := testwait.Context(t)
	monitor := connectToBroker(t, storetest.AdminURL(t, dsn))
	own := []int32{int32(db.PgConn().PID()), int32(monitor.PgConn().PID())}
	var compatibilityConn *pgx.Conn
	if selected["old-boot-progress-unrelated-build"] {
		compatibilityConn = connectToBroker(t, dsn)
		own = append(own, int32(compatibilityConn.PgConn().PID()))
	}
	awaitOnlyOwnBackends(t, db, own)
	r := raceResult{oldIdentity: oldIdentity, deadlocksBefore: databaseDeadlocks(t, db)}
	m := startRaceMonitor(t, monitor, app, own)
	var compatibility *unrelatedMonitor
	if compatibilityConn != nil {
		compatibility = startUnrelatedMonitor(t, compatibilityConn, app, m.exited)
	}
	a := startExplicitRunner(t, binary, dsn, app)
	m.follow(a.Exited)
	r.scanned = testwait.Until(t, "the builder's scan phase or its exit", func() (bool, bool) {
		select {
		case <-m.scan:
			return true, true
		default:
		}
		select {
		case <-a.Exited:
			return false, true
		default:
			return false, false
		}
	})
	if r.scanned {
		r.events.ScanPhase = m.scanAt
	}
	var old *brokerProcess
	var login *launcher
	if r.scanned && oldBroker != "" {
		f.binary = oldBroker
		started := time.Now()
		r.events.OldBroker.Start = started
		old = startBroker(t, brokerOptions{Binary: oldBroker, NoWaitForListening: true, Env: append(f.baseEnv(dsn, "http://127.0.0.1:0"), f.signInEnv()...)})
		bound, cancel := context.WithDeadline(ctx, started.Add(oldBootBound))
		if listenedWithin(bound, old) {
			r.events.OldBroker.Listen = time.Now()
			r.listenSeconds = r.events.OldBroker.Listen.Sub(started).Seconds()
			if healthWithin(bound, old.Addr) {
				r.events.OldBroker.Health = time.Now()
				r.healthSeconds = r.events.OldBroker.Health.Sub(started).Seconds()
				r.progress = readBuildProgress(t, db, m.scanPID)
				pods := podBroker{t: t, base: "http://" + old.Addr, issuer: f.issuer, key: f.podKey, audience: approvalPodAudience}
				r.during, login = authenticatedRoute(bound, pods, nil, "old-serving-during-build")
				r.during.Health = http.StatusOK
				if r.during.Authenticated {
					r.authenticatedAt = time.Now()
					r.events.OldBroker.Authenticated = r.authenticatedAt
					r.authenticatedSeconds = r.authenticatedAt.Sub(started).Seconds()
				}
			}
		}
		cancel()
		r.servedWithinBound = !r.authenticatedAt.IsZero() && r.authenticatedAt.Before(started.Add(oldBootBound))
	}
	var priorBoot unrelatedBoot
	if r.scanned && prior != nil && selected["old-boot-progress-unrelated-build"] {
		priorBoot = bootPredecessorDuringUnrelatedBuild(t, *prior, dsn, f, db, m.scanPID, login)
	}
	r.locks = testwait.Receive(t, "the lock monitor to reach the version record or the builder's exit", m.done)
	r.migrateExit = runnerExit(t, a, "its concurrent build")
	testwait.Receive(t, "the lock monitor to see the runner's exit", m.exited)
	r.events.RunnerExit = m.exitedAt
	_, r.finalValid, r.finalRecords = readProbeIndex(t, db)
	var compatibilityLocks unrelatedLocks
	if compatibility != nil {
		compatibilityLocks = testwait.Receive(t, "the mixed-key monitor to cover the unrelated statement's end", compatibility.done)
	}
	if priorBoot.process != nil {
		priorBoot.after = oldRoutesAfterBuild(t, f, priorBoot.process, priorBoot.login, "mixed-predecessor-after-unrelated-build")
		select {
		case <-priorBoot.process.Exited:
		default:
			priorBoot.process.Terminate(t)
		}
		priorBoot.process.WaitExit(t, "SIGTERM after the unrelated-build witness")
	}
	if old != nil {
		r.after = oldRoutesAfterBuild(t, f, old, login, "old-serving-after-build")
		select {
		case <-old.Exited:
		default:
			old.Terminate(t)
		}
		old.WaitExit(t, "SIGTERM after the race")
		r.old = reportedSQLStates(old.Log())
	}
	awaitOnlyOwnBackends(t, db, own)
	r.deadlocksAfter = databaseDeadlocks(t, db)
	r.runner = reportedSQLStates(a.Output.String())
	if selected["old-boot-during-index"] {
		failed, unknown := r.bootCauses()
		judgeObservation(e, "old-boot-during-index", "long-concurrent-build", "the previous broker, started in the builder's scan phase, answers health 200 and an authenticated route within 300 s; at health the builder's progress row is active and the fixture version unapplied; the concurrent statement stays active beyond 300 s with no sample of the builder's 8330001 or an old-boot wait on it; then the index is valid, its version applied once, migrate exits 0 and the old broker still serves", failed, unknown, r.fields())
	}
	if selected["old-boot-lock-observations"] {
		failed, unknown := r.lockCauses()
		judgeObservation(e, "old-boot-lock-observations", "long-concurrent-build", "samples at most 100 ms apart from the builder's start to the concurrent statement's end, at its version record or by an error, a deadlock or its backend's end; during the concurrent statement the builder holds the migration-runner class and no 8330001, and no old-boot backend waits on 8330001; pg_stat_database.deadlocks unchanged; no 40P01; a 55P03 only as a logged, retried version-table step with a later successful attempt", failed, unknown, r.fields())
	}
	if selected["old-boot-progress-unrelated-build"] {
		failed, unknown := compatibilityLocks.causes(r, priorBoot)
		observed := r.fields()
		observed["predecessor"], observed["mixed_key_locks"] = prior.identity, compatibilityLocks
		observed["predecessor_health_seconds"], observed["predecessor_authenticated_seconds"] = priorBoot.healthSeconds, priorBoot.authenticatedSeconds
		observed["predecessor_served_within_300s"], observed["predecessor_at_health"] = priorBoot.servedWithinBound, priorBoot.progress
		observed["predecessor_during_build"], observed["predecessor_after_build"] = priorBoot.during, priorBoot.after
		observed["predecessor_events"] = bootEvents{Start: priorBoot.startedAt, Health: priorBoot.healthAt, Authenticated: priorBoot.authenticatedAt}
		judgeObservation(e, "old-boot-progress-unrelated-build", "long-concurrent-build", "the actual #9293 predecessor serves health 200 and an authenticated route within its unchanged 300-second bound while the timestamped fixture build stays active beyond 300 s; the explicit runner holds MigrationRunner but no 8330002 or 8330001 during that unrelated build; any predecessor retries are completed idle statements with no retained transaction, snapshot or advisory waiter", failed, unknown, observed)
	}
}

// listenedWithin waits, within ctx's bound, for p's listening line, and records its address.
func listenedWithin(ctx context.Context, p *brokerProcess) bool {
	for {
		if addr, boot, ok := listeningIn(p.Log()); ok {
			p.Addr, p.Boot = addr, boot
			return true
		}
		select {
		case <-p.Exited:
			addr, boot, ok := listeningIn(p.Log())
			p.Addr, p.Boot = addr, boot
			return ok
		case <-ctx.Done():
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// healthWithin asks GET /healthz at addr until it answers 200 or ctx's bound passes.
func healthWithin(ctx context.Context, addr string) bool {
	for {
		if healthStatus(ctx, addr) == http.StatusOK {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// healthStatus is GET /healthz at addr over a connection of its own (as mustRequest sends), or 0
// when no answer came.
func healthStatus(ctx context.Context, addr string) int {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return 0
	}
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

// authenticatedRoute has a launcher, login or else one it logs in now, enroll the pod runtimeID
// and that pod ask for a secret, each request bounded by ctx. A step's failure is an observation,
// never a fatal stop, so the scenario still reaches its final judgment. It answers the route and
// the launcher, nil when no login succeeded.
func authenticatedRoute(ctx context.Context, pods podBroker, login *launcher, runtimeID string) (oldBootRoutes, *launcher) {
	var got oldBootRoutes
	if login == nil {
		key, body := pods.loginBody(approvalLauncherService, approvalLauncherAccount)
		var answer struct {
			CredentialID string `json:"credential_id"`
		}
		step := routeExchange(ctx, pods, "/v1/launcher-credentials/token", nil, body, http.StatusOK, &answer)
		if step.Failure == "" && answer.CredentialID == "" {
			step.Failure = "answer"
		}
		if got.Login = &step; step.Failure != "" {
			return got, nil
		}
		login = &launcher{key: key, credentialID: answer.CredentialID}
	}
	key, auth, body := pods.podEnrolment(*login, runtimeID, approvalPodAccount, "")
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	step := routeExchange(ctx, pods, "/v1/enrollments", auth, body, http.StatusCreated, &enrolled)
	if step.Failure == "" && enrolled.EnrollmentID == "" {
		step.Failure = "answer"
	}
	if got.Enrolment = &step; step.Failure != "" {
		return got, login
	}
	p := pod{runtimeID: runtimeID, key: key, enrollmentID: enrolled.EnrollmentID}
	request := pods.secretRequest(p, approvalSecretName)
	var reply requestReply
	asked := routeExchange(ctx, pods, "/v1/requests", pods.enrolmentProof(p, "/v1/requests"), request, http.StatusOK, &reply)
	if asked.Failure == "" && reply.State != "pending" {
		asked.Failure = "answer"
	}
	got.Request, got.Authenticated = &asked, asked.Failure == ""
	return got, login
}

// routeExchange POSTs body to path within ctx and decodes the answer into into when it has status
// want. Its failure is the step's observation.
func routeExchange(ctx context.Context, pods podBroker, path string, auth map[string]string, body any, want int, into any) routeStep {
	status, answer, err := pods.send(ctx, path, auth, body)
	step := routeStep{Status: status}
	switch {
	case err != nil && ctx.Err() != nil:
		step.Failure = "deadline"
	case err != nil:
		step.Failure = "transport"
	case status != want:
		step.Failure = "status"
	case json.Unmarshal(answer, into) != nil:
		step.Failure = "decode"
	}
	return step
}

// oldRoutesAfterBuild asks the old broker's health and an authenticated route once the build has
// ended, when it is still running and has logged its address, reusing login when one is given.
// runtimeID is the pod it enrolls, one of this boot's own: the predecessor's boot reuses the
// pinned broker's login, and that login's live enrollment of a pod refuses the same pod under a
// new key with 409 ALREADY_ENROLLED.
func oldRoutesAfterBuild(t *testing.T, f approvalFixture, old *brokerProcess, login *launcher, runtimeID string) oldBootRoutes {
	t.Helper()
	var got oldBootRoutes
	select {
	case <-old.Exited:
		return got
	default:
	}
	addr, boot, ok := listeningIn(old.Log())
	if !ok {
		return got
	}
	old.Addr, old.Boot = addr, boot
	ctx := testwait.Context(t)
	if got.Health = healthStatus(ctx, old.Addr); got.Health != http.StatusOK {
		return got
	}
	pods := podBroker{t: t, base: "http://" + old.Addr, issuer: f.issuer, key: f.podKey, audience: approvalPodAudience}
	got, _ = authenticatedRoute(ctx, pods, login, runtimeID)
	got.Health = http.StatusOK
	return got
}

// readBuildProgress reads the progress row of builder, the backend whose row showed the scan
// phase before the old broker started, and whether the fixture version is applied.
func readBuildProgress(t *testing.T, db *pgx.Conn, builder int32) buildProgress {
	t.Helper()
	var got buildProgress
	var rows int
	if err := db.QueryRow(testwait.Context(t), `select count(*), coalesce(max(phase), ''), coalesce(max(command), ''),
		exists(select from broker_schema_migrations where version = $2)
		from pg_stat_progress_create_index where pid = $1`, builder, int64(runnerIndexVersion)).Scan(&rows, &got.Phase, &got.Command, &got.VersionApplied); err != nil {
		t.Fatalf("read the builder's progress at health 200: %v", err)
	}
	got.Active = rows == 1
	return got
}

// readProbeIndex reads whether the probe index exists and is valid, and its version's records.
func readProbeIndex(t *testing.T, db *pgx.Conn) (exists, valid bool, records int) {
	t.Helper()
	if err := db.QueryRow(testwait.Context(t), `select to_regclass('maintenance_probe_index') is not null,
		coalesce((select indisvalid from pg_index where indexrelid = to_regclass('maintenance_probe_index')), false),
		(select count(*) from broker_schema_migrations where version = $1)`, int64(runnerIndexVersion)).Scan(&exists, &valid, &records); err != nil {
		t.Fatalf("read the probe index and its version: %v", err)
	}
	return exists, valid, records
}

// databaseDeadlocks is pg_stat_database.deadlocks of the test database.
func databaseDeadlocks(t *testing.T, db *pgx.Conn) int64 {
	t.Helper()
	var deadlocks int64
	if err := db.QueryRow(testwait.Context(t), "select deadlocks from pg_stat_database where datname = current_database()").Scan(&deadlocks); err != nil {
		t.Fatalf("read the database's deadlock count: %v", err)
	}
	return deadlocks
}

// awaitOnlyOwnBackends waits until every client backend of the test database but own has ended,
// so a process's counters are flushed and no earlier process's backend is read as the old boot's.
func awaitOnlyOwnBackends(t *testing.T, db *pgx.Conn, own []int32) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "every backend but the test's own to end", func() (int, bool) {
		var left int
		if err := db.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = current_database() and backend_type = 'client backend' and pid <> all($1::int4[])", own).Scan(&left); err != nil {
			t.Fatalf("read the database's backends: %v", err)
		}
		return left, left == 0
	})
}

// runnerExit waits for an explicit migrate command to exit and answers its code.
func runnerExit(t *testing.T, p *cmdtest.Process, after string) int {
	t.Helper()
	p.WaitExit(t, after)
	return p.Cmd.ProcessState.ExitCode()
}

// interruptedBuild is what an explicit migrate command interrupted in its real concurrent build
// left, and what the next command's repair made of it.
type interruptedBuild struct {
	RecordsWhileBuilding int  `json:"version_records_while_building"`
	InterruptedExit      int  `json:"interrupted_exit"`
	IndexAfterFailure    bool `json:"index_after_failure"`
	ValidAfterFailure    bool `json:"valid_after_failure"`
	RecordsAfterFailure  int  `json:"version_records_after_failure"`
	RepairExit           int  `json:"repair_exit"`
	ValidAfterRepair     bool `json:"valid_after_repair"`
	RecordsAfterRepair   int  `json:"version_records_after_repair"`
}

// failedBuild reports whether the first command's build really failed: it exited 1 and left its
// INVALID index.
func (b interruptedBuild) failedBuild() bool {
	return b.InterruptedExit == 1 && b.IndexAfterFailure && !b.ValidAfterFailure
}

// runInterruptedBuildRepair interrupts a real build from module's probe source that waits behind a
// writer, then lets the next real command repair it. Each record and validity is an observation,
// never a fatal stop.
func runInterruptedBuildRepair(t *testing.T, module, binary string) interruptedBuild {
	t.Helper()
	dsn, _, db := prepareMaintenance(t, module)
	ctx := testwait.Context(t)
	writer, err := pgx.Connect(ctx, storetest.AdminURL(t, dsn))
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
	var got interruptedBuild
	_, _, got.RecordsWhileBuilding = readProbeIndex(t, db)
	first.Terminate(t)
	got.InterruptedExit = runnerExit(t, first, "SIGTERM during its build")
	got.IndexAfterFailure, got.ValidAfterFailure, got.RecordsAfterFailure = readProbeIndex(t, db)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	second := startExplicitRunner(t, binary, dsn, "maintenance-repair")
	got.RepairExit = runnerExit(t, second, "its repair")
	_, got.ValidAfterRepair, got.RecordsAfterRepair = readProbeIndex(t, db)
	return got
}

// A run whose samples catch the builder's 8330001 during the concurrent statement, as the held-key
// control's do, fails both race properties. The same run with a gapped, failed or missing sample
// is UNKNOWN and keeps that violation among its failed parts: a disqualified run catches no control.
func TestASamplingGapLeavesTheRaceUnknownEvenBesideAViolation(t *testing.T) {
	t.Parallel()
	at := time.Now()
	clean := raceResult{
		scanned: true, healthSeconds: 40, servedWithinBound: true, authenticatedAt: at,
		progress: buildProgress{Active: true, Phase: scanPhase},
		locks: raceLocks{Samples: 15400, MaxGapMS: 25, StatementSamples: 15300, StatementSeconds: 305, ScanPhaseSeen: true,
			OldBackendsSeen: true, StatementEnd: statementRecorded, Ended: "version-record", lastStatement: at.Add(time.Minute)},
		finalValid: true, finalRecords: 1,
		after: oldBootRoutes{Health: http.StatusOK, Authenticated: true},
	}
	violating := clean
	violating.locks.BuilderBootKeyDuringStatement, violating.locks.OldBootWaitDuringStatement = 3, 3
	gaps := map[string]func(*raceLocks){
		"sample gap":          func(l *raceLocks) { l.MaxGapMS = 150 },
		"failed sample query": func(l *raceLocks) { l.QueryErrors = 1 },
		"no statement sample": func(l *raceLocks) { l.StatementSamples = 0 },
	}
	for property, causes := range map[auditProperty]func(raceResult) ([]string, []string){
		"old-boot-during-index":      raceResult.bootCauses,
		"old-boot-lock-observations": raceResult.lockCauses,
	} {
		if got := raceVerdict(causes(clean)); got != auditPass {
			t.Errorf("%s of a clean run = %s, want PASS", property, got)
		}
		if got := raceVerdict(causes(violating)); got != auditFail {
			t.Errorf("%s of a violating run = %s, want FAIL", property, got)
		}
		for gap, apply := range gaps {
			for _, run := range []struct {
				name     string
				r        raceResult
				violates bool
			}{{"clean", clean, false}, {"violating", violating, true}} {
				apply(&run.r.locks)
				failed, unknown := causes(run.r)
				if got := raceVerdict(failed, unknown); got != auditUnknown || (len(failed) > 0) != run.violates {
					t.Errorf("%s of a %s run with a %s = %s with %d failed parts, want UNKNOWN keeping each violation", property, run.name, gap, got, len(failed))
				}
			}
		}
	}
}

// The held-key control's build ends before its version record (CI run 47744196421): the old boot
// waits on the builder's 8330001, the build waits for the old boot's transaction, and a deadlock
// ends the statement while the builder's backend stays connected. The monitor sampled from the
// builder's start to that end, so its samples cover the statement, and the builder's 8330001 and
// the old boot's wait they show fail both race properties, whichever end they saw. The same run
// with a sample gap is UNKNOWN for both, keeping the violation among its failed parts. A monitor
// whose last sample still showed the statement leaves old-boot-lock-observations UNKNOWN, while
// old-boot-during-index judges what the run did: a builder that died mid-statement fails it by its
// exit and its invalid index, as before. A covered build that failed with no violation fails
// old-boot-during-index, and its lock observations pass.
func TestAnEarlyEndedStatementIsJudgedWhenTheSamplesCoverItsEnd(t *testing.T) {
	t.Parallel()
	at := time.Now()
	held := raceResult{
		scanned: true,
		locks: raceLocks{Samples: 15340, MaxGapMS: 27, StatementSamples: 15305, StatementSeconds: 306, ScanPhaseSeen: true,
			BuilderBootKeyDuringStatement: 15305, OldBootWaitDuringStatement: 15303, BuilderBootKeyOutsideStatement: 32,
			OldBackendsSeen: true, StatementEnd: statementFailed, Ended: "builder-exit", lastStatement: at},
		migrateExit: 1, deadlocksAfter: 1,
		runner: reportedErrors{SQLStates: map[string]int{"40P01": 1}, Deadlocks: 1},
		after:  oldBootRoutes{Health: http.StatusOK, Authenticated: true},
	}
	sampled := []string{
		"a sample during the concurrent statement shows the builder's granted 8330001",
		"a sample during the concurrent statement shows the old boot waiting on 8330001",
	}
	gapped, stoppedHeld := held, held
	gapped.locks.MaxGapMS = 150
	stoppedHeld.locks.StatementEnd, stoppedHeld.locks.Ended = statementRunning, "stopped"
	failedBuild := held
	failedBuild.locks.BuilderBootKeyDuringStatement, failedBuild.locks.OldBootWaitDuringStatement, failedBuild.locks.BuilderBootKeyOutsideStatement = 0, 0, 0
	failedBuild.deadlocksAfter, failedBuild.runner = 0, reportedErrors{}
	died := failedBuild
	died.locks.StatementEnd, died.migrateExit = statementRunning, -1
	for property, c := range map[auditProperty]struct {
		causes func(raceResult) ([]string, []string)
		// failedBuild is the verdict of a covered build that failed with no violation, and
		// stopped that of a run whose monitor's last sample still showed the statement.
		failedBuild, stopped auditStatus
	}{
		"old-boot-during-index":      {raceResult.bootCauses, auditFail, auditFail},
		"old-boot-lock-observations": {raceResult.lockCauses, auditPass, auditUnknown},
	} {
		for _, end := range []string{statementFailed, statementBackendGone, statementBuilt, statementRecorded} {
			r := held
			r.locks.StatementEnd = end
			failed, unknown := c.causes(r)
			if got := raceVerdict(failed, unknown); got != auditFail || !slices.Contains(failed, sampled[0]) || !slices.Contains(failed, sampled[1]) {
				t.Errorf("%s of a covered statement that ended %q beside a violating sample = %s, failed %q, unjudged %q; want FAIL naming both samples", property, end, got, failed, unknown)
			}
		}
		if failed, unknown := c.causes(gapped); raceVerdict(failed, unknown) != auditUnknown || !slices.Contains(failed, sampled[0]) {
			t.Errorf("%s of an early-ended statement with a sample gap: failed %q, unjudged %q; want UNKNOWN keeping the violation", property, failed, unknown)
		}
		for name, run := range map[string]struct {
			r        raceResult
			violates bool
		}{
			"a held key's run whose monitor stopped while the statement ran": {stoppedHeld, true},
			"a builder that died while its statement ran":                    {died, false},
		} {
			failed, unknown := c.causes(run.r)
			if got := raceVerdict(failed, unknown); got != c.stopped || slices.Contains(failed, sampled[0]) != run.violates {
				t.Errorf("%s of %s = %s, failed %q, unjudged %q; want %s keeping any violation", property, name, got, failed, unknown, c.stopped)
			}
		}
		if failed, unknown := c.causes(failedBuild); raceVerdict(failed, unknown) != c.failedBuild || len(unknown) > 0 {
			t.Errorf("%s of a covered build that failed with no violation: failed %q, unjudged %q; want %s", property, failed, unknown, c.failedBuild)
		}
	}
}

// The old broker's authenticated route records each step's status or failure, a request held past
// its bound included, and stops neither the test nor the steps' caller, so the race reaches its
// final judgment.
func TestTheOldBrokersRouteObservesEachFailureWithoutStopping(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "pod-key")
	reply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	login, enrol := reply(http.StatusOK, `{"credential_id":"credential-1"}`), reply(http.StatusCreated, `{"enrollment_id":"enrollment-1"}`)
	answered := func(status int) *routeStep { return &routeStep{Status: status} }
	failed := func(status int, why string) *routeStep { return &routeStep{Status: status, Failure: why} }
	for _, c := range []struct {
		name              string
		login, enrol, ask http.HandlerFunc
		held, reuse       bool
		want              oldBootRoutes
	}{
		{name: "served", login: login, enrol: enrol, ask: reply(http.StatusOK, `{"state":"pending"}`),
			want: oldBootRoutes{Login: answered(http.StatusOK), Enrolment: answered(http.StatusCreated), Request: answered(http.StatusOK), Authenticated: true}},
		{name: "login refused", login: reply(http.StatusServiceUnavailable, `{}`), want: oldBootRoutes{Login: failed(http.StatusServiceUnavailable, "status")}},
		{name: "login not JSON", login: reply(http.StatusOK, "not json"), want: oldBootRoutes{Login: failed(http.StatusOK, "decode")}},
		{name: "login without a credential", login: reply(http.StatusOK, `{}`), want: oldBootRoutes{Login: failed(http.StatusOK, "answer")}},
		{name: "login held past the bound", held: true, want: oldBootRoutes{Login: failed(0, "deadline")}},
		{name: "reused login's enrollment refused", reuse: true, enrol: reply(http.StatusForbidden, `{}`), want: oldBootRoutes{Enrolment: failed(http.StatusForbidden, "status")}},
		{name: "request not pending", login: login, enrol: enrol, ask: reply(http.StatusOK, `{"state":"granted"}`),
			want: oldBootRoutes{Login: answered(http.StatusOK), Enrolment: answered(http.StatusCreated), Request: failed(http.StatusOK, "answer")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			release := make(chan struct{})
			if c.held {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
				c.login = func(_ http.ResponseWriter, r *http.Request) {
					select {
					case <-r.Context().Done():
					case <-release:
					}
				}
			}
			mux := http.NewServeMux()
			for path, handler := range map[string]http.HandlerFunc{"/v1/launcher-credentials/token": c.login, "/v1/enrollments": c.enrol, "/v1/requests": c.ask} {
				if handler != nil {
					mux.Handle("POST "+path, handler)
				}
			}
			// A connection of its own for each request: no request reuses an idle connection that
			// another test's server, closing, closes under it.
			server := httptest.NewUnstartedServer(mux)
			server.Config.SetKeepAlivesEnabled(false)
			server.Start()
			t.Cleanup(server.Close)
			t.Cleanup(func() { close(release) })
			var by *launcher
			if c.reuse {
				by = &launcher{key: proofKey(t), credentialID: "credential-0"}
			}
			pods := podBroker{t: t, base: server.URL, issuer: issuer, key: key, audience: approvalPodAudience}
			got, kept := authenticatedRoute(ctx, pods, by, "route-under-test")
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("route = %s, want %s", fieldsOf(map[string]any{"route": got}), fieldsOf(map[string]any{"route": c.want}))
			}
			if wantKept := c.reuse || c.want.Login != nil && c.want.Login.Failure == ""; (kept != nil) != wantKept {
				t.Errorf("route kept launcher %v, want one: %t", kept, wantKept)
			}
		})
	}
}

// servingBoot is what one serving boot of a probe build migrated, with its two probe files
// pending: the transactional source file, and the concurrent-index file after it. Head serving
// runs no migration (servingGate); this is an earlier release's boot, which the closed-set
// scenarios start. Loader is what its log says of the loader it ran, which must stay LoadBuilt
// with no closed-set file pending.
type servingBoot struct {
	Listened        bool       `json:"listened"`
	CleanStop       bool       `json:"clean_stop"`
	SourceRecords   int        `json:"source_version_records"`
	IndexRecords    int        `json:"index_version_records"`
	IndexExists     bool       `json:"index_relation_exists"`
	PendingWarnings int        `json:"pending_file_warnings"`
	Loader          bootLoader `json:"loader"`
}

// skipped is the serving boot's contract: it serves after applying the transactional prefix, and
// neither executes nor records the pending concurrent-index file.
func (b servingBoot) skipped() bool {
	return b.Listened && b.SourceRecords == 1 && b.IndexRecords == 0 && !b.IndexExists
}

// causes are serving-boot-skips-concurrent's failed parts and the evidence it lacks (withAbsent):
// a boot that breaks its contract (skipped), or whose log shows it ran the parsing Load.
func (b servingBoot) causes() (failed, absent []string) {
	if !b.skipped() {
		failed = append(failed, "the serving boot did not serve with the source version recorded, or built or recorded the pending concurrent index")
	}
	loaderFailed, absent := b.Loader.keptCauses("the serving boot with only a timestamped concurrent file pending")
	return append(failed, loaderFailed...), absent
}
