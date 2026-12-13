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
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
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
	PID         int32  `json:"pid"`
	State       string `json:"state"`
	Idle        bool   `json:"no_transaction_or_snapshot"`
	Waiter      bool   `json:"advisory_waiter"`
	Mixed       bool   `json:"holds_8330002"`
	Boot        bool   `json:"holds_8330001"`
	Runner      bool   `json:"holds_migration_runner"`
	Build       bool   `json:"shared_index_statement"`
	IdleRetries int    `json:"completed_idle_retries"`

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

// awaitMixedContention waits until app either completes two idle tries of an advisory key, each a
// statement of its own with no transaction, snapshot or lock wait left between them, or shows what
// rules that out: a statement on index, an advisory waiter, a try with a key held, or a process
// that served or exited.
func awaitMixedContention(t *testing.T, db *pgx.Conn, p *brokerProcess, app, index string) closedSession {
	t.Helper()
	tries := map[int32]time.Time{}
	return testwait.Until(t, app+" to retry 8330002 while idle or to compete for "+index, func() (closedSession, bool) {
		s := readClosedSession(t, db, app, index)
		if s.Build || s.Waiter {
			return s, true
		}
		if s.State == "idle" && strings.HasPrefix(s.query, "select pg_try_advisory_lock(") {
			if !s.Idle || s.Mixed || s.Boot {
				return s, true
			}
			first, seen := tries[s.PID]
			if seen && s.started.After(first) {
				s.IdleRetries = 2
				return s, true
			}
			if !seen {
				tries[s.PID] = s.started
			}
		}
		if _, _, served := listeningIn(p.Log()); served {
			return s, true
		}
		select {
		case <-p.Exited:
			return s, true
		default:
			return s, false
		}
	})
}

// awaitClosedBuilder waits for app's running statement on index, or for its process to exit.
func awaitClosedBuilder(t *testing.T, db *pgx.Conn, exited <-chan struct{}, app, index string) closedSession {
	t.Helper()
	return testwait.Until(t, app+"'s concurrent statement on "+index, func() (closedSession, bool) {
		s := readClosedSession(t, db, app, index)
		if s.Build {
			return s, true
		}
		select {
		case <-exited:
			return s, true
		default:
			return s, false
		}
	})
}

// finishClosedServing waits for p to serve or exit, stops it, and answers whether it served.
func finishClosedServing(t *testing.T, p *brokerProcess) bool {
	t.Helper()
	served := testwait.Until(t, "the serving boot to serve or exit", func() (bool, bool) {
		if _, _, ok := listeningIn(p.Log()); ok {
			return true, true
		}
		select {
		case <-p.Exited:
			return false, true
		default:
			return false, false
		}
	})
	select {
	case <-p.Exited:
	default:
		p.Terminate(t)
	}
	p.WaitExit(t, "the closed-set serving boot")
	return served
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

// runClosedSetBootLock holds 8330002 while the real serving boot reaches the pending closed set,
// then holds a writer on each closed table and releases the key, so each build it starts is seen
// running, with the keys its backend holds.
func runClosedSetBootLock(t *testing.T, module, binary string, e *auditEvidence) {
	t.Helper()
	ctx := testwait.Context(t)
	dsn, f, db, indexes := pendingClosedSet(t, module)
	release, err := advisory.Hold(ctx, db, advisory.MixedMigration())
	if err != nil {
		t.Fatal(err)
	}
	writers := []pgx.Tx{holdIndexTable(t, dsn, indexes[0].table, "row exclusive"), holdIndexTable(t, dsn, indexes[1].table, "row exclusive")}
	const app = "maintenance-closed-boot"
	boot := startClosedServing(t, binary, dsn, app, f)
	waiting := awaitMixedContention(t, db, boot, app, indexes[0].index)
	if err := release(ctx); err != nil {
		t.Fatal(err)
	}
	var builders []closedSession
	for i, index := range indexes {
		builders = append(builders, awaitClosedBuilder(t, db, boot.Exited, app, index.index))
		if err := writers[i].Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	served := finishClosedServing(t, boot)
	complete := closedSetComplete(t, db, indexes)
	observed := map[string]any{"while_key_held": waiting, "builds": builders, "served": served, "closed_set_complete_timestamp_pending": complete}
	if !served || !complete {
		e.unknown("closed-set-boot-lock", "actual-closed-set-boot", "a completed serving boot that built and recorded 0061/0062", fieldsOf(observed))
		return
	}
	ok := waiting.IdleRetries == 2
	for _, build := range builders {
		ok = ok && build.Build && build.Mixed && !build.Boot && !build.Runner
	}
	e.judge("closed-set-boot-lock", "actual-closed-set-boot", ok, "while another session holds 8330002 the real serving boot only retries it idle; it builds each pending closed numbered index while its backend holds 8330002, without 8330001 or MigrationRunner, and leaves the timestamped concurrent file pending", observed)
}

// runClosedSetRecheck lets another holder of 8330002 build and record 0061 while the real serving
// boot waits for that key. A table lock taken before the release makes any later statement of
// the boot on 0061's index wait where a sample sees it, even one IF NOT EXISTS would skip.
func runClosedSetRecheck(t *testing.T, module, binary string, e *auditEvidence) {
	t.Helper()
	ctx := testwait.Context(t)
	dsn, f, db, indexes := pendingClosedSet(t, module)
	release, err := advisory.Hold(ctx, db, advisory.MixedMigration())
	if err != nil {
		t.Fatal(err)
	}
	const app = "maintenance-closed-recheck"
	boot := startClosedServing(t, binary, dsn, app, f)
	waiting := awaitMixedContention(t, db, boot, app, indexes[0].index)
	if waiting.IdleRetries != 2 {
		e.unknown("closed-set-recheck", "recorded-while-boot-waits", "the serving boot waits idle for 8330002 before 0061", fieldsOf(map[string]any{"while_key_held": waiting}))
		_ = release(ctx)
		finishClosedServing(t, boot)
		return
	}
	shared := indexes[0]
	if _, err := db.Exec(ctx, shared.SQL); err != nil {
		t.Fatalf("build %s as the other holder: %v", shared.Name, err)
	}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if err := advisory.Xact(ctx, tx, advisory.Migrate()); err != nil {
			return err
		}
		return pgmigrate.Record(ctx, tx, "broker_schema_migrations", shared.Migration)
	}); err != nil {
		t.Fatalf("record %s as the other holder: %v", shared.Name, err)
	}
	var record string
	if err := db.QueryRow(ctx, "select row_to_json(m)::text from broker_schema_migrations m where version=$1", int64(shared.Version)).Scan(&record); err != nil {
		t.Fatal(err)
	}
	gate := holdIndexTable(t, dsn, shared.table, "share update exclusive")
	if err := release(ctx); err != nil {
		t.Fatal(err)
	}
	rebuild := testwait.Until(t, "the boot to pass the recorded file or start its statement", func() (closedSession, bool) {
		s := readClosedSession(t, db, app, shared.index)
		if s.Build {
			return s, true
		}
		if _, _, ok := listeningIn(boot.Log()); ok {
			return s, true
		}
		select {
		case <-boot.Exited:
			return s, true
		default:
			return s, false
		}
	})
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	served := finishClosedServing(t, boot)
	var unchanged bool
	if err := db.QueryRow(ctx, "select row_to_json(m)::text=$2 from broker_schema_migrations m where version=$1", int64(shared.Version), record).Scan(&unchanged); err != nil {
		t.Fatal(err)
	}
	complete := closedSetComplete(t, db, indexes)
	observed := map[string]any{"while_key_held": waiting, "recorded_by_other_holder": shared.Name, "boot_statement_on_recorded_index": rebuild, "record_unchanged": unchanged, "served": served, "closed_set_complete_timestamp_pending": complete}
	if !served || !complete {
		e.unknown("closed-set-recheck", "recorded-while-boot-waits", "a completed serving boot after another holder recorded 0061", fieldsOf(observed))
		return
	}
	e.judge("closed-set-recheck", "recorded-while-boot-waits", !rebuild.Build && unchanged, "after the boot's idle retries, another holder of 8330002 builds and records 0061; once the key is free the boot rechecks the version table under it, starts no statement on 0061's index and leaves its record unchanged", observed)
}

// runClosedSetBuilderExclusion starts the head's explicit migrate and then the actual #9293
// serving boot on one pending 0061. A table lock keeps every CREATE INDEX CONCURRENTLY on its
// table from starting, so neither build can leave an INVALID index the other would repair, and a
// second builder of the same shared index is seen waiting beside the first.
func runClosedSetBuilderExclusion(t *testing.T, module, binary string, prior mixedPredecessor, e *auditEvidence) {
	t.Helper()
	ctx := testwait.Context(t)
	dsn, f, db, indexes := pendingClosedSet(t, module)
	shared := indexes[0]
	gate := holdIndexTable(t, dsn, shared.table, "share update exclusive")
	const app, oldApp = "maintenance-shared-runner", "maintenance-shared-predecessor"
	runner := startExplicitRunner(t, binary, dsn, app)
	builder := awaitClosedBuilder(t, db, runner.Exited, app, shared.index)
	old := startClosedServing(t, prior.build.Broker, dsn, oldApp, f)
	attempt := awaitMixedContention(t, db, old, oldApp, shared.index)
	still := readClosedSession(t, db, app, shared.index)
	twoBuilders := builder.Build && still.Build && attempt.Build
	if twoBuilders {
		old.Terminate(t)
		old.WaitExit(t, "the second builder, stopped before the table lock is released")
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	exit := runnerExit(t, runner, "its shared closed-set build")
	served := false
	if !twoBuilders {
		served = finishClosedServing(t, old)
	}
	var records int
	if err := db.QueryRow(ctx, "select count(*) from broker_schema_migrations where version=any($1::bigint[])", []int64{int64(indexes[0].Version), int64(indexes[1].Version)}).Scan(&records); err != nil {
		t.Fatal(err)
	}
	observed := map[string]any{"predecessor": prior.identity, "explicit_builder": builder, "explicit_still_building": still.Build, "predecessor_attempt": attempt, "two_builders_of_one_shared_index": twoBuilders, "predecessor_served": served, "migrate_exit": exit, "closed_version_records": records}
	if exit != 0 || records != 2 || !builder.Build || !twoBuilders && (!served || attempt.IdleRetries != 2) {
		e.unknown("closed-set-builder-exclusion", "explicit-versus-9293-boot", "a completed witness of the explicit 0061 build beside the actual #9293 serving boot", fieldsOf(observed))
		return
	}
	e.judge("closed-set-builder-exclusion", "explicit-versus-9293-boot", !twoBuilders && builder.Mixed && builder.Runner && !builder.Boot, "explicit migrate builds 0061 holding MigrationRunner and 8330002 and no 8330001; the #9293 serving boot only retries 8330002 idle, with no transaction, snapshot or lock wait, and never runs a second statement on that shared index", observed)
}
