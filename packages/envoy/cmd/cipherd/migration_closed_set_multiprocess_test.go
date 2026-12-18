//go:build multiprocess

package main

import (
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/migrationid"
)

// closedIndex is one concurrent file of the closed numbered set, with the table its build locks
// and the index it creates.
type closedIndex struct {
	pgmigrate.Migration
	table, index string
}

// closedIndexes reads module's own migrations and answers the concurrent files at or below the
// series' migrationid.ClosedAt, the set both releases' boots build.
func closedIndexes(t *testing.T, module string) []closedIndex {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(os.DirFS(filepath.Join(module, "internal/cipher/store")), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	names := make(map[int]string, len(migrations))
	for _, migration := range migrations {
		names[migration.Version] = migration.Name
	}
	closing, err := migrationid.ClosedAt(names)
	if err != nil {
		t.Fatal(err)
	}
	targets := map[int]closedIndex{
		61: {table: "oauth_access_tokens", index: "oauth_access_tokens_signin"},
		62: {table: "launcher_credentials", index: "launcher_credentials_thumbprint"},
	}
	var indexes []closedIndex
	for _, migration := range migrations {
		if !migration.NonTransactional || migration.Version > closing {
			continue
		}
		index, ok := targets[migration.Version]
		fields := strings.Fields(migration.SQL)
		builds := false
		for i := 0; ok && i+2 < len(fields); i++ {
			builds = builds || fields[i] == index.index && fields[i+1] == "on" && fields[i+2] == index.table
		}
		if !builds {
			t.Fatalf("closed numbered concurrent file %s is not the shared sign-in index the predecessor builds", migration.Name)
		}
		index.Migration = migration
		indexes = append(indexes, index)
	}
	if len(indexes) != len(targets) {
		t.Fatalf("closed numbered set at %d holds %d concurrent files; want 0061 and 0062", closing, len(indexes))
	}
	return indexes
}

type mixedPredecessor struct {
	build    releaseBuild
	identity map[string]any
}

// maintenancePredecessor is the serving broker of the release this change rolls beside, from the
// one baseline builder (releaseBuilds): BASELINE_SHA's archived source and the binary built from
// it, whose version stamp names that commit. CI's shallow checkout holds no history to prove
// ancestry, so the source proves it carries the #9293 runner by holding 0061/0062 byte for byte as
// non-transactional files of its closed numbered set: a runner without the mixed path refuses them.
func maintenancePredecessor(t *testing.T, module string) mixedPredecessor {
	t.Helper()
	base := releaseBuilds(t).Base
	head, prior := closedIndexes(t, module), closedIndexes(t, base.Module)
	files := make([]map[string]any, len(head))
	for i := range head {
		if head[i].Version != prior[i].Version || head[i].Name != prior[i].Name || head[i].Checksum != prior[i].Checksum {
			t.Fatalf("the predecessor's closed file %s differs from the head's", prior[i].Name)
		}
		files[i] = map[string]any{"version": prior[i].Version, "name": prior[i].Name, "checksum": prior[i].Checksum}
	}
	stamp, err := stampedCommit(base.Broker)
	if err != nil || stamp != base.Commit {
		t.Fatalf("the predecessor binary's main.buildCommit is %q (%v), not its source %s", stamp, err, base.Commit)
	}
	return mixedPredecessor{build: base, identity: map[string]any{
		"source_commit":        base.Commit,
		"runner_source_sha256": runtimeBinaryDigest(t, filepath.Join(base.Module, "internal/cipher/store/store.go")),
		"closed_files":         files,
		"binary":               map[string]any{"path": base.Broker, "sha256": runtimeBinaryDigest(t, base.Broker), "source_root": base.Module, "head": base.Commit, "stamped_commit": stamp, "flags": []string{"-trimpath", "-ldflags", "-X main.buildCommit=" + base.Commit}},
	}}
}

// stampedCommit reads the string main.buildCommit holds in the executable at path, which the
// build's -X set. The build info cannot answer: Go records no -ldflags for a -trimpath build
// (go.dev/issue/52372).
func stampedCommit(path string) (string, error) {
	f, err := elf.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	symbols, err := f.Symbols()
	if err != nil {
		return "", err
	}
	for _, symbol := range symbols {
		if symbol.Name != "main.buildCommit" {
			continue
		}
		header, err := loadedBytes(f, symbol.Value, 16)
		if err != nil {
			return "", fmt.Errorf("main.buildCommit's string header: %w", err)
		}
		value, err := loadedBytes(f, f.ByteOrder.Uint64(header[:8]), f.ByteOrder.Uint64(header[8:]))
		if err != nil {
			return "", fmt.Errorf("main.buildCommit's bytes: %w", err)
		}
		return string(value), nil
	}
	return "", errors.New("the executable has no symbol main.buildCommit")
}

// loadedBytes reads n bytes at virtual address addr from the file bytes of f's loaded segments. An
// unstamped string variable lies past its segment's file bytes, in zeroed memory, and is refused.
func loadedBytes(f *elf.File, addr, n uint64) ([]byte, error) {
	for _, p := range f.Progs {
		if p.Type == elf.PT_LOAD && addr >= p.Vaddr && addr+n <= p.Vaddr+p.Filesz {
			b := make([]byte, n)
			_, err := p.ReadAt(b, int64(addr-p.Vaddr))
			return b, err
		}
	}
	return nil, fmt.Errorf("%d bytes at %#x lie in no loaded segment's file bytes", n, addr)
}

// pendingClosedSet is a migrated test database whose two closed numbered indexes and their
// versions are gone, so the next run finds 0061 pending right after a complete transactional
// prefix, and its tables exist for a test to lock before any build starts.
func pendingClosedSet(t *testing.T, module string) (string, approvalFixture, *pgx.Conn, []closedIndex) {
	t.Helper()
	dsn := storetest.URL(t)
	db := connectToBroker(t, dsn)
	indexes := closedIndexes(t, module)
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		for _, index := range indexes {
			if _, err := tx.Exec(ctx, "drop index "+pgx.Identifier{index.index}.Sanitize()); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "delete from broker_schema_migrations where version=$1", int64(index.Version)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("make the closed numbered set pending: %v", err)
	}
	return dsn, newApprovalFixture(t), db, indexes
}

func startClosedServing(t *testing.T, binary, dsn, app string, f approvalFixture) *brokerProcess {
	t.Helper()
	return startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: append(f.baseEnv(runnerDSN(t, dsn, app), "http://127.0.0.1:0"), f.signInEnv()...)})
}

// holdIndexTable holds table in mode in an open transaction of its own until the caller rolls it
// back: row exclusive keeps a started build waiting for writers, and share update exclusive keeps
// any CREATE INDEX CONCURRENTLY on that table from starting.
func holdIndexTable(t *testing.T, dsn, table, mode string) pgx.Tx {
	t.Helper()
	conn := connectToBroker(t, dsn)
	tx, err := conn.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(testwait.Context(t), "lock table "+pgx.Identifier{table}.Sanitize()+" in "+mode+" mode"); err != nil {
		t.Fatal(err)
	}
	return tx
}

// closedSession is one reading of a process's backend (application_name): what it runs and which
// advisory keys it holds or waits on.
type closedSession struct {
	PID    int32  `json:"pid"`
	State  string `json:"state"`
	Idle   bool   `json:"no_transaction_or_snapshot"`
	Waiter bool   `json:"advisory_waiter"`
	Mixed  bool   `json:"holds_8330002"`
	Boot   bool   `json:"holds_8330001"`
	Runner bool   `json:"holds_migration_runner"`
	Build  bool   `json:"shared_index_statement"`

	query   string
	started time.Time
}

// readClosedSession reads app's backend that runs a concurrent statement, else the one whose last
// statement was an advisory try, else its latest. Build is a running CREATE or DROP INDEX
// CONCURRENTLY of index, waiting on a lock or not.
func readClosedSession(t *testing.T, db *pgx.Conn, app, index string) closedSession {
	t.Helper()
	var s closedSession
	err := db.QueryRow(testwait.Context(t), `select a.pid, coalesce(a.state,''), coalesce(a.query,''), coalesce(a.query_start,'epoch'),
		a.xact_start is null and a.backend_xid is null and a.backend_xmin is null,
		exists(select from pg_locks l where l.pid=a.pid and l.locktype='advisory' and not l.granted),
		exists(select from pg_locks l where l.pid=a.pid and l.locktype='advisory' and l.granted and l.classid=0 and l.objid=8330002 and l.objsubid=1),
		exists(select from pg_locks l where l.pid=a.pid and l.locktype='advisory' and l.granted and l.classid=0 and l.objid=8330001 and l.objsubid=1),
		exists(select from pg_locks l where l.pid=a.pid and l.locktype='advisory' and l.granted and l.objsubid=1
			and l.classid::bigint=((hashtextextended('cipher-migration-runner:',0)>>32)&4294967295)
			and l.objid::bigint=(hashtextextended('cipher-migration-runner:',0)&4294967295))
		from pg_stat_activity a where a.datname=current_database() and a.application_name=$1
		order by coalesce(a.state='active' and (a.query ilike '%create index concurrently%' or a.query ilike '%drop index concurrently%'), false) desc,
			coalesce(a.query like 'select pg_try_advisory_lock(%', false) desc, a.query_start desc nulls last limit 1`, app).
		Scan(&s.PID, &s.State, &s.query, &s.started, &s.Idle, &s.Waiter, &s.Mixed, &s.Boot, &s.Runner)
	if err != nil && err != pgx.ErrNoRows {
		t.Fatalf("read %s's backend: %v", app, err)
	}
	query := strings.ToLower(s.query)
	s.Build = s.State == "active" && strings.Contains(query, index) &&
		(strings.Contains(query, "create index concurrently") || strings.Contains(query, "drop index concurrently"))
	return s
}

// closedSetComplete reports both closed numbered indexes valid and recorded once each, and the
// probe's timestamped concurrent file still unbuilt and unrecorded.
func closedSetComplete(t *testing.T, db *pgx.Conn, indexes []closedIndex) bool {
	t.Helper()
	var complete bool
	if err := db.QueryRow(testwait.Context(t), `select
		(select count(*) from broker_schema_migrations where version=any($1::bigint[]))=2
		and (select count(*) from pg_index where indexrelid in (to_regclass($2),to_regclass($3)) and indisvalid)=2
		and not exists(select from broker_schema_migrations where version=$4)
		and to_regclass('maintenance_probe_index') is null`,
		[]int64{int64(indexes[0].Version), int64(indexes[1].Version)}, indexes[0].index, indexes[1].index, int64(runnerIndexVersion)).Scan(&complete); err != nil {
		t.Fatalf("read the closed numbered set: %v", err)
	}
	return complete
}

// runClosedSetBootLock holds each closed table with a writer, as the explicit-runner proofs hold
// 0061, so each head-boot build has a progress row while samples read its backend. The boot's
// statement record names its first closed-set statement and last version record. A second boot on
// the then fully recorded database runs with its own statement record. Each boot's own log says
// which loader it ran (readBootLoader).
func runClosedSetBootLock(t *testing.T, module, binary string, e *auditEvidence, selected map[string]bool) {
	t.Helper()
	ctx := testwait.Context(t)
	dsn, f, db, indexes := pendingClosedSet(t, module)
	capture, through := closedCapture(t, dsn)
	const app = "maintenance-closed-boot"
	monitor := startClosedMonitor(t, dsn, app)
	writers := []pgx.Tx{holdIndexTable(t, dsn, indexes[0].table, "row exclusive"), holdIndexTable(t, dsn, indexes[1].table, "row exclusive")}
	boot := startClosedServing(t, binary, through, app, f)
	var builders []closedSession
	for i, index := range indexes {
		builders = append(builders, awaitClosedProgress(t, db, boot.Exited, app, index.index))
		// awaitClosedProgress polls faster than the monitor samples, so a writer released on its
		// answer alone can let the build end between two samples, and no sample judges it.
		testwait.Until(t, "a monitor sample of the boot's held "+index.index, func() (bool, bool) {
			select {
			case <-boot.Exited:
				return false, true
			default:
				return true, monitor.sampledBuild(app, index.index)
			}
		})
		if err := writers[i].Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	health := closedHealth(t, boot)
	statements := closedStatements(capture, indexes)
	var first, last time.Time
	for _, s := range statements {
		if s.Change && first.IsZero() {
			first = s.Start
		}
		if s.Committed {
			last = s.End
		}
	}
	if !last.IsZero() {
		testwait.Until(t, "the record's 100 ms unlock grace to pass", func() (bool, bool) {
			passed := !time.Now().Before(last.Add(raceSampleBound))
			return passed, passed
		})
	}
	samples := monitor.finish(t)
	stopClosedBoot(t, boot)
	complete := closedSetComplete(t, db, indexes)
	secondCapture, secondDSN := closedCapture(t, dsn)
	second := startClosedServing(t, binary, secondDSN, "maintenance-recorded-boot", f)
	secondHealth := closedHealth(t, second)
	stopClosedBoot(t, second)
	secondStatements := closedStatements(secondCapture, indexes)
	pendingLoader, recordedLoader := readBootLoader(boot.Log()), readBootLoader(second.Log())
	o := closedBootObservation{FirstStatement: first, LastRecord: last, Health: health, Samples: samples, RecordedBootAttempts: closedMixedAttempts(secondStatements),
		RecordedBootVersionStatements: closedVersionTableStatements(secondStatements), RecordedBootServed: complete && !secondHealth.IsZero()}
	observed := map[string]any{"held_builders": builders, "statements": statements, "first_closed_statement_at": first, "last_closed_record_at": last,
		"health_200_at": health, "max_gap_ms": closedMaxGap(samples, first, o.postHealth()), "sample_gaps": closedGapRecords(samples, first, o.postHealth()),
		"samples": samples, "closed_set_complete_timestamp_pending": complete,
		"fully_recorded_boot_8330002_attempts": o.RecordedBootAttempts, "fully_recorded_boot_version_table_statements": o.RecordedBootVersionStatements,
		"fully_recorded_boot_statements": secondStatements, "fully_recorded_boot_health_200_at": secondHealth,
		"held_head_boot_loader": pendingLoader, "fully_recorded_boot_loader": recordedLoader}
	if selected["closed-set-boot-lock"] {
		failed, unknown := o.lockCauses()
		if health.IsZero() || !complete {
			unknown = append(unknown, "the boot did not reach health 200 with 0061/0062 recorded and the timestamped file pending")
		}
		loaderFailed, loaderAbsent := pendingLoader.switchedCauses(indexes)
		failed = append(failed, loaderFailed...)
		judgeObservation(e, "closed-set-boot-lock", "held-head-boot", "from the boot's first 0061/0062 build or cleanup statement through the first sample after its health 200, samples at most 100 ms apart, at least one during a held build with its progress row, each sample during such a statement showing the boot's granted 8330002 and no granted 8330001; the boot's log up to its listening line holds the parsing Load's line and the switch line naming a pending 0061/0062", failed, withAbsent(failed, unknown, loaderAbsent), observed)
	}
	if selected["closed-set-boot-release"] {
		failed, unknown, absent := o.releaseCauses()
		loaderFailed, loaderAbsent := recordedLoaderCauses(pendingLoader, recordedLoader, indexes)
		failed, absent = append(failed, loaderFailed...), append(absent, loaderAbsent...)
		judgeObservation(e, "closed-set-boot-release", "held-head-boot-and-recorded-boot", "each sample at least 100 ms after the boot's last 0061/0062 version record, and the first sample after its health 200, shows no head-boot backend holding granted 8330002; the next boot on the fully recorded database, whose record holds its version-table statements, sends no advisory-lock statement on 8330002 in any form, and its log up to its listening line holds neither the parsing Load's line nor a switch line, which shows LoadBuilt only beside the held boot's two lines", failed, withAbsent(failed, unknown, absent), observed)
	}
}

// runClosedSetRecheck starts the head boot while explicit migrate's real 0061 build is held, after
// its progress row. Statement records alone decide: index state, counts and version rows cannot,
// since both files are CREATE INDEX CONCURRENTLY IF NOT EXISTS.
func runClosedSetRecheck(t *testing.T, module, binary string, e *auditEvidence) {
	t.Helper()
	dsn, f, db, indexes := pendingClosedSet(t, module)
	explicitCapture, explicitDSN := closedCapture(t, dsn)
	bootCapture, bootDSN := closedCapture(t, dsn)
	gate := holdIndexTable(t, dsn, indexes[0].table, "row exclusive")
	const explicitApp, bootApp = "maintenance-recheck-explicit", "maintenance-recheck-boot"
	explicit := startExplicitRunner(t, binary, explicitDSN, explicitApp)
	builder := awaitClosedProgress(t, db, explicit.Exited, explicitApp, indexes[0].index)
	boot := startClosedServing(t, binary, bootDSN, bootApp, f)
	awaitClosedAttempt(t, boot.Exited, bootCapture, indexes, func() bool { return readClosedSession(t, db, bootApp, indexes[0].index).Waiter })
	if err := gate.Rollback(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	exit := runnerExit(t, explicit, "its held 0061 build")
	health := closedHealth(t, boot)
	stopClosedBoot(t, boot)
	explicitStatements, bootStatements := closedStatements(explicitCapture, indexes), closedStatements(bootCapture, indexes)
	failed, unknown, absent, summary := closedRecheckCauses(explicitStatements, bootStatements, exit == 0 && !health.IsZero())
	if !builder.Build {
		unknown = append(unknown, "no progress row of explicit migrate's held 0061 build")
	}
	judgeObservation(e, "closed-set-recheck", "explicit-records-while-head-boot-waits", "the head boot's statement record shows a refused try of 8330002 while explicit migrate holds it around its held 0061 build, no 0061 build, cleanup or version statement during that hold, explicit's 0061 record before its unlock, and no head-boot 0061 statement after that record", failed, withAbsent(failed, unknown, absent),
		map[string]any{"explicit_progress": builder, "explicit_statements": explicitStatements, "boot_statements": bootStatements, "recheck": summary, "migrate_exit": exit, "boot_health_200_at": health})
}

// runClosedSetBuilderExclusion runs the explicit-first order for closed-set-builder-exclusion and
// the boot-first order for it and for closed-set-idle-retry. A control must fail the exclusion in
// each order, so orders that disagree leave it UNKNOWN.
func runClosedSetBuilderExclusion(t *testing.T, module, binary string, prior mixedPredecessor, e *auditEvidence, selected map[string]bool) {
	t.Helper()
	if selected["closed-set-builder-exclusion"] {
		explicitFirst := runClosedBuilderOrder(t, module, binary, prior, false, e, selected)
		bootFirst := runClosedBuilderOrder(t, module, binary, prior, true, e, selected)
		if explicitFirst != bootFirst {
			e.unknown("closed-set-builder-exclusion", "both-start-orders", "the explicit-first and boot-first orders reach the same verdict", fieldsOf(map[string]any{"explicit_first": explicitFirst, "boot_first": bootFirst}))
		}
		return
	}
	runClosedBuilderOrder(t, module, binary, prior, true, e, selected)
}
