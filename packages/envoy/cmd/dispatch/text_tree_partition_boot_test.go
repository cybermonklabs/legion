package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDryRunDoesNotRequireCoveringIndexMigrations(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `delete from schema_migrations
		where version in (20261221100612, 20261221120305, 20261221211037)`); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	url := database.Pool.Config().ConnString()
	opened, ok := openUnmigrated(ctx, "dry-run control", url, &output)
	if !ok {
		t.Fatalf("optional covering indexes blocked the dry run: %s", output.String())
	}
	opened.Pool.Close()
	output.Reset()
	opened, ok = openMigratedWithoutBlockSchema(ctx, "maintenance control", url, &output)
	if !ok {
		t.Fatalf("optional indexes blocked the maintenance command: %s", output.String())
	}
	opened.Pool.Close()
	var optionalRecorded int
	if err := database.Pool.QueryRow(ctx, `select count(*) from schema_migrations
		where version in (20261221100612, 20261221120305, 20261221211037)`).Scan(&optionalRecorded); err != nil {
		t.Fatal(err)
	}
	if optionalRecorded != 0 {
		t.Fatalf("maintenance command ran %d optional migrations", optionalRecorded)
	}
	if _, err := database.Pool.Exec(ctx, `delete from schema_migrations where version = 20261222072730`); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	opened, ok = openUnmigrated(ctx, "dry-run control", url, &output)
	if ok {
		opened.Pool.Close()
		t.Fatal("the dry run accepted a missing required migration")
	}
	if !strings.Contains(output.String(), "20261222072730") {
		t.Fatalf("the dry run did not name the missing required migration: %s", output.String())
	}
}

func TestDispatchServesWhileCoveringIndexesWaitForAnOldSnapshot(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	ctx := testwait.Context(t)
	deferred := []int{20261221100612, 20261221120305, 20261221211037, 20261222175303, 20261222175305, 20261222175310}
	database := storetest.OpenFrom(t, "Dispatch serving schema of a database that applied each file, without deferred indexes", func(url string) error {
		db, err := store.Open(ctx, url)
		if err != nil {
			return err
		}
		defer db.Pool.Close()
		// The newest baseline builds the covering indexes of an empty database itself, so the
		// template applies each file but the deferred ones, as a database older than the baseline did.
		set, err := store.EmbeddedMigrations()
		if err != nil {
			return err
		}
		var versions []int
		for _, migration := range set {
			if migration.Baseline == nil && !slices.Contains(deferred, migration.Version) {
				versions = append(versions, migration.Version)
			}
		}
		// Finish unrelated concurrent index builds before taking the old
		// snapshot. Only the deferred indexes should wait behind it.
		if err := db.MigrateVersions(ctx, nil, versions); err != nil {
			return err
		}
		_, err = db.BuildSearchIndexes(ctx)
		return err
	})
	// Name the startup bug immediately instead of waiting for its five-minute timeout.
	if _, err := database.Pool.Exec(ctx, `
		create function require_deferred_tree_index() returns event_trigger language plpgsql as $$
		begin
			if current_query() ilike '%create index concurrently if not exists legion_current_tree_above%'
				and current_setting('lock_timeout') <> '0' then
				raise exception 'legion_current_tree_above still gates startup';
			end if;
		end $$;
		create event trigger require_deferred_tree_index on ddl_command_start when tag in ('CREATE INDEX')
			execute function require_deferred_tree_index();
	`); err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	tx, err := holder.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `select pg_current_snapshot()`); err != nil {
		t.Fatal(err)
	}
	pid := holder.PgConn().PID()
	url := database.Pool.Config().ConnString()
	options := dispatchOptions{SigningKey: multiprocessSigningKey}
	first := startDispatchProcessWith(t, url, options)
	first.waitHealthy(t)
	testwait.Until(t, "covering index waiting for the older snapshot", func() (bool, bool) {
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `select exists (
			select from pg_stat_progress_create_index where datname = current_database()
			and relid = 'user_threads'::regclass and phase = 'waiting for old snapshots' and current_locker_pid = $1
		)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	// A second start must not queue behind the building process's advisory key.
	second := startDispatchProcessWith(t, url, options)
	second.waitHealthy(t)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "all six deferred indexes built and recorded", func() (int, bool) {
		var built int
		if err := database.Pool.QueryRow(ctx, `select count(*)
			from (values (20261221100612, 'user_threads_unread_covering'),
			             (20261221120305, 'user_threads_dismissed_covering'),
			             (20261221211037, 'legion_current_tree_above'),
			             (20261222175303, 'server_build_announcements_unpublished'),
			             (20261222175305, 'issue_task_progress_rules_rule'),
			             (20261222175310, 'server_processes_heartbeat_at')) as wanted(version, name)
			join schema_migrations using (version)
			join pg_index i on i.indexrelid = to_regclass(wanted.name)
			where i.indisvalid and i.indisready and i.indislive`).Scan(&built); err != nil {
			t.Fatal(err)
		}
		return built, built == 6
	})
}

// textTreePartitionOf reports whether text_trees has an attached partition named for version.
func textTreePartitionOf(t *testing.T, database *store.Store, version int) bool {
	t.Helper()
	partitions, err := store.TextTreePartitions(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the partitions of text_trees: %v", err)
	}
	for _, p := range partitions {
		if p.Name == fmt.Sprintf("text_trees_v%d", version) && !p.DetachPending {
			return true
		}
	}
	return false
}

// holdTextTreesParent holds SHARE UPDATE EXCLUSIVE on text_trees itself, not its partitions, as a
// retention's detach or FINALIZE in another process does, until release is called or t ends. An
// ensure's ATTACH waits for it. The caller calls release on the test goroutine, the only one that
// uses the holder's connection.
func holdTextTreesParent(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `lock table only public.text_trees in share update exclusive mode`); err != nil {
		t.Fatalf("hold text_trees: %v", err)
	}
	released := false
	release = func() {
		if !released {
			released = true
			_ = held.Rollback(context.Background())
		}
	}
	t.Cleanup(release)
	return release
}

// The boot makes the partition of this build's display-tree version, trying again after a lock
// timeout: a lock on text_trees holds its ATTACH back until the boot has tried the ATTACH a second
// time, which it does only after the first ended with its lock timeout, and then it makes the
// partition. The boot's ensure runs on a goroutine of its own; the lock's holder stays on the test
// goroutine, which releases it and then reads the ensure's result.
func TestTheBootMakesThisVersionsPartitionOnceALockOnTextTreesEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	release := holdTextTreesParent(t, database)
	result := startBootEnsure(database, version)

	// attachWaitStart is when the boot's ATTACH began to wait for the lock on text_trees, where one
	// waits.
	attachWaitStart := func() (time.Time, bool) {
		var started time.Time
		err := database.Pool.QueryRow(ctx, `select l.waitstart from pg_stat_activity a
			join pg_locks l on l.pid = a.pid and not l.granted
			where a.datname = current_database() and a.pid <> pg_backend_pid() and a.query ilike '%attach partition%'
			  and l.locktype = 'relation' and l.relation = 'public.text_trees'::regclass and l.waitstart is not null`).Scan(&started)
		return started, err == nil
	}
	first := testwait.Until(t, "the boot's ATTACH to wait for the lock on text_trees", attachWaitStart)
	var returned *bootEnsure
	testwait.Until(t, "the boot to try its ATTACH again after its lock timeout, or to return", func() (time.Time, bool) {
		select {
		case r := <-result:
			returned = &r
			return time.Time{}, true
		default:
		}
		started, waiting := attachWaitStart()
		return started, waiting && started.After(first)
	})
	release()
	ensured := returned
	if ensured == nil {
		r := <-result
		ensured = &r
	}
	if ensured.err != nil {
		t.Fatalf("the boot's ensure under a lock released after its second ATTACH answered %v, want it to make the partition", ensured.err)
	}
	if returned != nil {
		t.Fatalf("the boot's ensure returned after %s before it tried its ATTACH again, under a lock it could not take", ensured.took)
	}
	if !textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has no partition of version %d after the boot's ensure", version)
	}
}

// A lock on text_trees that outlasts the boot's window ends the ensure with the lock timeout, which
// the boot logs before it serves; it makes no partition, and the store path makes it later.
func TestTheBootsEnsureEndsWithTheLockTimeoutAtTheEndOfItsWindow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	holdTextTreesParent(t, database)
	const window = 1500 * time.Millisecond

	began := time.Now()
	err := ensureTextTreePartitionAtBoot(context.Background(), database.Pool, version, window)
	took := time.Since(began)
	if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Errorf("the boot's ensure under a lock that outlasts its window answered %v, want the lock timeout 55P03", err)
	}
	if took < window || took > window+5*time.Second {
		t.Errorf("the boot's ensure returned after %s, want about its window %s", took, window)
	}
	if textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has a partition of version %d although the lock outlasted the boot's window", version)
	}
}

// A boot whose version only a detach-pending partition covers, while another process holds the
// partition key for its own repair, does not give up: it tries again until the key is free - here a
// second and a half into its window - and then repairs the partition itself. The boot's ensure runs
// on a goroutine of its own; the key's holder stays on the test goroutine.
func TestTheBootRepairsAPendingPartitionOnceAnotherProcessLetsGoOfTheKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	if err := store.EnsureTextTreePartition(ctx, database.Pool, version); err != nil {
		t.Fatalf("make the partition of version %d: %v", version, err)
	}
	storetest.LeaveTextTreePartitionPending(t, database, fmt.Sprintf("text_trees_v%d", version))
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, store.TextTreePartitionLockKey); err != nil {
		t.Fatalf("hold the partition key: %v", err)
	}
	const held = 1500 * time.Millisecond

	result := startBootEnsure(database, version)
	// While another session holds the key the boot's tries are refused at once by
	// pg_try_advisory_lock, which leaves nothing in pg_locks or pg_stat_activity to wait for; the
	// span is the absence the test proves, the boot neither repairing nor giving up while it is held.
	testwait.Span(t, held, "the boot's refused tries of the partition key leave no state to wait on; the span shows it neither repairs nor gives up while another session holds the key")
	select {
	case early := <-result:
		t.Fatalf("the boot's ensure returned %v after %s, while another session held the partition key", early.err, early.took)
	default:
	}
	if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1)`, store.TextTreePartitionLockKey); err != nil {
		t.Errorf("let go of the partition key: %v", err)
	}
	ensured := <-result
	if ensured.err != nil {
		t.Fatalf("the boot's ensure beside a holder of the partition key answered %v, want it to repair the partition once the key is free", ensured.err)
	}
	if !textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has no attached partition of version %d after the boot's ensure", version)
	}
}

// holdOldTransaction opens a REPEATABLE READ transaction on a connection of its own, which has
// read, and commits a transaction id after it, so a FINALIZE started later waits for it (on its
// virtualxid lock). The caller ends it; the connection closes when t ends.
func holdOldTransaction(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	old, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Close(context.Background()) })
	snapshot, err := old.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// bootEnsure is what ensureTextTreePartitionAtBoot answered on its goroutine, and after how long.
type bootEnsure struct {
	err  error
	took time.Duration
}

// startBootEnsure runs ensureTextTreePartitionAtBoot for version over the boot's window on a
// goroutine of its own, and answers the channel its result arrives on.
func startBootEnsure(database *store.Store, version int) <-chan bootEnsure {
	result := make(chan bootEnsure, 1)
	began := time.Now()
	go func() {
		err := ensureTextTreePartitionAtBoot(context.Background(), database.Pool, version, textTreePartitionBootWindow)
		result <- bootEnsure{err, time.Since(began)}
	}()
	return result
}

// awaitSecondFinalize waits until the boot starts a FINALIZE after the one that started at first -
// its try again after that one's lock timeout - or returns, and answers its result where it
// returned first and whether a second FINALIZE started. The caller ends what held the first back
// once it returns.
func awaitSecondFinalize(t *testing.T, database *store.Store, first time.Time, result <-chan bootEnsure) (*bootEnsure, bool) {
	t.Helper()
	var ensured *bootEnsure
	retried := testwait.Until(t, "the boot to start a second FINALIZE or return", func() (bool, bool) {
		select {
		case r := <-result:
			ensured = &r
			return false, true
		default:
		}
		var again bool
		if err := database.Pool.QueryRow(context.Background(), `select exists(select from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and state = 'active'
			  and query ilike '%detach partition%finalize%' and query_start > $1)`, first).Scan(&again); err != nil {
			t.Fatal(err)
		}
		return again, again
	})
	return ensured, retried
}

// A boot whose version only a detach-pending partition covers, while a transaction older than the
// repair's FINALIZE stays open past the FINALIZE's lock timeout - until the boot has started a
// second FINALIZE, which it does only after the first ended with its lock timeout (55P03) - does
// not give up: it repairs the partition once the old transaction ends, within its window. The old
// transaction stays on the test goroutine; the boot's ensure runs on a goroutine of its own.
func TestTheBootRepairsAPendingPartitionOnceAnOldSnapshotEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	if err := store.EnsureTextTreePartition(ctx, database.Pool, version); err != nil {
		t.Fatalf("make the partition of version %d: %v", version, err)
	}
	storetest.LeaveTextTreePartitionPending(t, database, fmt.Sprintf("text_trees_v%d", version))
	snapshot := holdOldTransaction(t, database)
	result := startBootEnsure(database, version)
	first := testwait.Until(t, "the boot's FINALIZE to wait for the old transaction", func() (time.Time, bool) {
		var started time.Time
		err := database.Pool.QueryRow(ctx, `select a.query_start from pg_stat_activity a
			join pg_locks l on l.pid = a.pid and not l.granted and l.locktype = 'virtualxid'
			where a.datname = current_database() and a.pid <> pg_backend_pid()
			  and a.query ilike '%detach partition%finalize%'`).Scan(&started)
		return started, err == nil
	})
	ensured, retried := awaitSecondFinalize(t, database, first, result)
	if err := snapshot.Rollback(ctx); err != nil {
		t.Errorf("end the old transaction: %v", err)
	}
	if ensured == nil {
		r := <-result
		ensured = &r
	}
	if ensured.err != nil {
		t.Fatalf("the boot's ensure beside an old transaction answered %v after %s, want it to try again and repair the partition once the transaction ends", ensured.err, ensured.took)
	}
	if !retried {
		t.Fatalf("the boot's ensure repaired the partition after %s with no second FINALIZE: its first did not wait for the old transaction", ensured.took)
	}
	if !textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has no attached partition of version %d after the boot's ensure", version)
	}
}

// The reviewer's probe of two waits in one FINALIZE: the boot's FINALIZE first waits for a lock on
// text_trees, then for a transaction older than itself. Each wait has its own 14 s lock timeout, so
// the second ends with 55P03 about 16 s in - before the statement timeout, which is long for that
// reason - and the boot tries again and repairs the partition once the old transaction ends. With
// a statement timeout of 15 s the same FINALIZE ended with 57014 at 15 s, which the boot does not
// retry, and the partition stayed pending.
//
// Both holds end on what the test reads, not on a timer, so the probe does not depend on when the
// FINALIZE starts: the lock on text_trees once the FINALIZE has waited 2 s for it (pg_locks'
// waitstart), and the old transaction once the boot has started a second FINALIZE, its try after
// the 55P03, or has returned. The holders stay on the test goroutine; the boot's ensure runs on a
// goroutine of its own.
func TestTheBootRepairsAPendingPartitionPastALockWaitAndThenAnOldSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	if err := store.EnsureTextTreePartition(ctx, database.Pool, version); err != nil {
		t.Fatalf("make the partition of version %d: %v", version, err)
	}
	storetest.LeaveTextTreePartitionPending(t, database, fmt.Sprintf("text_trees_v%d", version))
	releaseParent := holdTextTreesParent(t, database)
	snapshot := holdOldTransaction(t, database)
	const parentWait = 2 * time.Second

	result := startBootEnsure(database, version)
	began := time.Now()

	// The first FINALIZE, once it has waited parentWait for the lock on text_trees.
	first := testwait.Until(t, "the boot's FINALIZE to wait 2 s for the lock on text_trees", func() (time.Time, bool) {
		var started time.Time
		err := database.Pool.QueryRow(ctx, `select a.query_start from pg_stat_activity a
			join pg_locks l on l.pid = a.pid and not l.granted
			where a.datname = current_database() and a.pid <> pg_backend_pid()
			  and a.query ilike '%detach partition%finalize%'
			  and l.locktype = 'relation' and l.relation = 'public.text_trees'::regclass
			  and clock_timestamp() - l.waitstart >= make_interval(secs => $1)`, parentWait.Seconds()).Scan(&started)
		return started, err == nil
	})
	releaseParent()
	t.Logf("the first FINALIZE began %s after the boot's ensure and waited %s for text_trees", first.Sub(began).Round(time.Millisecond), parentWait)

	// Then the boot's second FINALIZE, or its return.
	ensured, retried := awaitSecondFinalize(t, database, first, result)
	if err := snapshot.Rollback(ctx); err != nil {
		t.Errorf("end the old transaction: %v", err)
	}
	if ensured == nil {
		r := <-result
		ensured = &r
	}
	t.Logf("the boot's ensure returned after %s with %v (second FINALIZE seen: %t)", ensured.took.Round(time.Millisecond), ensured.err, retried)
	if ensured.err != nil {
		t.Fatalf("the boot's ensure behind a %s wait for text_trees and then an old transaction answered %v after %s, want it to try again and repair the partition once the transaction ends", parentWait, ensured.err, ensured.took)
	}
	if !retried {
		t.Fatalf("the boot's ensure repaired the partition after %s with no second FINALIZE: its first did not wait for the old transaction, so the probe held nothing back", ensured.took)
	}
	if !textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has no attached partition of version %d after the boot's ensure", version)
	}
}

// A process boots over a database whose text_trees holds no partition of its version and makes
// it before it serves, with the display tree fill off, so nothing but the boot makes it.
func TestABootedProcessHasMadeThePartitionOfItsVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	if textTreePartitionOf(t, database, version) {
		t.Fatalf("control: a fresh database already holds the partition of version %d", version)
	}
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_TEXT_TREE_FILL": "off"}})
	process.waitHealthy(t)
	if !textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has no partition of version %d once the process serves:\n%s", version, process.Output.String())
	}
}

// migrateWithoutThisVersionsPartition runs `envoy-dispatch migrate` over database under env and then
// drops the partition of this build's display-tree version that migrate made, the state a step
// whose own ensure failed leaves, and returns that version.
func migrateWithoutThisVersionsPartition(t *testing.T, database *store.Store, env map[string]string) int {
	t.Helper()
	releaseResult(t, env, 0, "", "migrate")
	version := pmdoc.DisplayTreeVersionNow()
	if !textTreePartitionOf(t, database, version) {
		t.Fatalf("control: migrate made no partition of version %d", version)
	}
	if _, err := database.Pool.Exec(context.Background(), fmt.Sprintf(`drop table public.text_trees_v%d`, version)); err != nil {
		t.Fatal(err)
	}
	return version
}

// A step-on process boots, with the display tree fill off, over a database `envoy-dispatch migrate`
// prepared whose text_trees holds no partition of its version. It runs no partition ensure of its
// own, and nothing in this test stores a tree before it is ready, so it reaches /readyz 200 with
// the partition still absent, the public catalog unchanged and no DDL recorded, and the first
// display tree it stores, a comment's, makes the partition (store.InsertTextTrees' ensure).
func TestAStepOnProcessIsReadyOverAMissingPartitionAndItsFirstStoreMakesIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	env := stepEnvironment(t, database)
	env["DISPATCH_TEXT_TREE_FILL"] = "off"
	version := migrateWithoutThisVersionsPartition(t, database, env)
	assertNoDDL := installDDLWitness(t, database)
	catalog := publicCatalog(t, database)
	process := stepProcess(t, database, env)
	waitReadyz(t, process)
	if textTreePartitionOf(t, database, version) {
		t.Fatalf("the step-on process made the partition of version %d before it was ready:\n%s", version, process.Output.String())
	}
	if !slices.Equal(catalog, publicCatalog(t, database)) {
		t.Errorf("the public catalog changed by the time the step-on process was ready:\n%s", process.Output.String())
	}
	assertNoDDL()
	process.call(t, http.MethodPost, "/api/v1/projects", `{"key":"TREE","name":"Display trees"}`, http.StatusCreated)
	created := process.call(t, http.MethodPost, "/api/v1/issues",
		encodedBody(t, map[string]any{"project": "TREE", "title": "A missing partition", "force": true}), http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("create the issue: %v: %s", err, created)
	}
	if textTreePartitionOf(t, database, version) {
		t.Fatalf("the partition of version %d was made before the first display tree was stored:\n%s", version, process.Output.String())
	}
	process.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		encodedBody(t, map[string]any{"body": "The first store at this version makes its partition."}), http.StatusCreated)
	testwait.Until(t, "the first store to make the partition and store a tree at its version", func() (int, bool) {
		var stored int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from public.text_trees where version = $1`, version).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		return stored, stored > 0 && textTreePartitionOf(t, database, version)
	})
}

// A step-on process runs no migration, but it checks text_trees once its prerequisites hold, as a
// step-off boot does after its migrations: over the state a revert of the partitioning leaves, a
// plain text_trees with the partitioning migrations recorded, it refuses to start, naming the
// state, before its readiness gate opens, and leaves the table as it is.
func TestAStepOnBootOverTheTextTreesARevertLeftPlainRefusesToStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	env := stepEnvironment(t, database)
	env["DISPATCH_TEXT_TREE_FILL"] = "off"
	releaseResult(t, env, 0, "", "migrate")
	if _, err := database.Pool.Exec(ctx, `drop table public.text_trees`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create table public.text_trees (
		sum bytea not null, mode smallint not null, version integer not null, tree bytea not null,
		created_at timestamptz not null default now(), primary key (sum, mode, version))`); err != nil {
		t.Fatal(err)
	}
	process := stepProcess(t, database, env)
	process.WaitExit(t, "a step-on boot over a text_trees a revert left plain")
	if code := process.Cmd.ProcessState.ExitCode(); code == 0 {
		t.Errorf("the step-on process exited 0, want a refusal:\n%s", process.Output.String())
	}
	if refused := process.logLines("dispatch: text_trees is not partitioned; refusing to start"); len(refused) != 1 {
		t.Errorf("the step-on process wrote %d refusal lines, want one:\n%s", len(refused), process.Output.String())
	}
	if strings.Contains(process.Output.String(), gateOpenedLine) {
		t.Errorf("the step-on process opened its readiness gate before it refused:\n%s", process.Output.String())
	}
	var kind string
	if err := database.Pool.QueryRow(ctx, `select relkind::text from pg_class where oid = 'public.text_trees'::regclass`).Scan(&kind); err != nil {
		t.Fatal(err)
	}
	if kind != "r" {
		t.Errorf("text_trees is of kind %q after the refused boot, want the plain table r", kind)
	}
}

// A step-on process starts the display tree fill, whose pass begins with the partition ensure and
// whose retention detaches and drops partitions, only once its readiness gate has opened: the fill's
// start line follows the gate's in the log, once. Over a database `envoy-dispatch migrate` prepared
// whose text_trees holds no partition of its version, the fill, on as by default, then makes it.
func TestAStepOnProcessStartsTheDisplayTreeFillOnceReady(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	env := stepEnvironment(t, database)
	version := migrateWithoutThisVersionsPartition(t, database, env)
	process := stepProcess(t, database, env)
	waitReadyz(t, process)
	fillStarted := `msg="` + textTreeFillStartLine + `"`
	process.WaitForOutput(t, fillStarted)
	testwait.Until(t, "the fill to make the partition of this version", func() (bool, bool) {
		made := textTreePartitionOf(t, database, version)
		return made, made
	})
	out := process.Output.String()
	if gate, start := strings.Index(out, gateOpenedLine), strings.Index(out, fillStarted); gate < 0 || start < gate {
		t.Errorf("the display tree fill started at byte %d of the log and the readiness gate opened at byte %d; want the start after the gate", start, gate)
	}
	if n := strings.Count(out, fillStarted); n != 1 {
		t.Errorf("the display tree fill started %d times, want once", n)
	}
}

// A process of this build boots over the state a revert of the partitioning leaves: text_trees a
// plain table while schema_migrations records the three partitioning migrations, so its migrations
// run nothing. It refuses to start, naming the state, and prints, on a line of its own and as it is,
// the command after which this build's next migrations partition the table again, so an operator
// copies it as written, not through slog's quoting; and it leaves the table as it is, rather than
// serve a table no partition ensure can attach to. The control is the slog line, which carries the
// same refusal with its quotes escaped, so the command is not in it as written.
func TestABootOverTheTextTreesARevertLeftPlainRefusesToStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `drop table public.text_trees`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create table public.text_trees (
		sum bytea not null, mode smallint not null, version integer not null, tree bytea not null,
		created_at timestamptz not null default now(), primary key (sum, mode, version))`); err != nil {
		t.Fatal(err)
	}
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_TEXT_TREE_FILL": "off"}})
	process.WaitExit(t, "booting over a text_trees a revert left plain")
	if code := process.Cmd.ProcessState.ExitCode(); code == 0 {
		t.Errorf("the process exited 0, want a refusal:\n%s", process.Output.String())
	}
	if refused := process.logLines("dispatch: text_trees is not partitioned; refusing to start"); len(refused) != 1 || strings.Contains(refused[0], store.TextTreesRecoveryCommand) {
		t.Errorf("control: the process wrote %d slog refusal lines, want one, with the command's quotes escaped:\n%s", len(refused), process.Output.String())
	}
	if printed := process.logLines(store.TextTreesRecoveryCommand); len(printed) != 1 || !strings.HasPrefix(printed[0], "text_trees is not partitioned") {
		t.Errorf("the process printed the command %q as written on %d lines, want once, on the refusal's own line:\n%s", store.TextTreesRecoveryCommand, len(printed), process.Output.String())
	}
	var kind string
	if err := database.Pool.QueryRow(ctx, `select relkind::text from pg_class where oid = 'public.text_trees'::regclass`).Scan(&kind); err != nil {
		t.Fatal(err)
	}
	if kind != "r" {
		t.Errorf("text_trees is of kind %q after the refused boot, want the plain table r", kind)
	}
}
