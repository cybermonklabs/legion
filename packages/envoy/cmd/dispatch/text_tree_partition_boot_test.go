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
		storetest.WithBuildDeadline(db)
		defer db.Pool.Close()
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
		if _, err := db.MigrateVersions(ctx, nil, versions); err != nil {
			return err
		}
		_, err = db.BuildSearchIndexes(ctx)
		return err
	})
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
	second := startDispatchProcessWith(t, url, options)
	second.waitHealthy(t)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "all ten deferred indexes built and recorded", func() (int, bool) {
		var built int
		if err := database.Pool.QueryRow(ctx, `select count(*)
			from (values (20261221100612, 'user_threads_unread_covering'),
			             (20261221120305, 'user_threads_dismissed_covering'),
			             (20261221211037, 'legion_current_tree_above'),
			             (20261222175303, 'server_build_announcements_unpublished'),
			             (20261222175305, 'issue_task_progress_rules_rule'),
			             (20261222175310, 'server_processes_heartbeat_at'),
			             (20261230170001, 'comments_direct_session_created'),
			             (20261230170002, 'comments_broadcast_position'),
			             (20261230170058, 'comments_naming_no_node'),
			             (20261230170100, 'comments_direct_roots')) as wanted(version, name)
			join schema_migrations using (version)
			join pg_index i on i.indexrelid = to_regclass(wanted.name)
			where i.indisvalid and i.indisready and i.indislive`).Scan(&built); err != nil {
			t.Fatal(err)
		}
		return built, built == 10
	})
}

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

func TestTheBootMakesThisVersionsPartitionOnceALockOnTextTreesEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	storetest.DropTextTreePartition(t, database, version)
	release := holdTextTreesParent(t, database)
	result := startBootEnsure(database, version)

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

// If this test fails because it is brittle, delete it.
func TestTheBootsEnsureEndsWithTheLockTimeoutAtTheEndOfItsWindow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	storetest.DropTextTreePartition(t, database, version)
	holdTextTreesParent(t, database)
	const window = 1500 * time.Millisecond

	began := time.Now()
	err := ensureTextTreePartitionAtBoot(context.Background(), database.Pool, version, window)
	took := time.Since(began)
	if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Errorf("the boot's ensure under a lock that outlasts its window answered %v, want the lock timeout %s", err, pgerrcode.LockNotAvailable)
	}
	if took < window || took > window+5*time.Second {
		t.Errorf("the boot's ensure returned after %s, want about its window %s", took, window)
	}
	if textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has a partition of version %d although the lock outlasted the boot's window", version)
	}
}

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

type bootEnsure struct {
	err  error
	took time.Duration
}

func startBootEnsure(database *store.Store, version int) <-chan bootEnsure {
	result := make(chan bootEnsure, 1)
	began := time.Now()
	go func() {
		err := ensureTextTreePartitionAtBoot(context.Background(), database.Pool, version, textTreePartitionBootWindow)
		result <- bootEnsure{err, time.Since(began)}
	}()
	return result
}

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

func TestABootedProcessHasMadeThePartitionOfItsVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	storetest.DropTextTreePartition(t, database, version)
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_TEXT_TREE_FILL": "off"}})
	process.waitHealthy(t)
	if !textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has no partition of version %d once the process serves:\n%s", version, process.Output.String())
	}
}

func migrateWithoutThisVersionsPartition(t *testing.T, database *store.Store, env map[string]string) int {
	t.Helper()
	releaseResult(t, env, 0, "", "migrate")
	version := pmdoc.DisplayTreeVersionNow()
	storetest.DropTextTreePartition(t, database, version)
	return version
}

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
	if refused := process.linesMatching(logLine("dispatch: text_trees is not partitioned; refusing to start")); len(refused) != 1 {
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
	if refused := process.linesMatching(logLine("dispatch: text_trees is not partitioned; refusing to start")); len(refused) != 1 || strings.Contains(refused[0].Raw, store.TextTreesRecoveryCommand) {
		t.Errorf("control: the process wrote %d slog refusal lines, want one, with the command's quotes escaped:\n%s", len(refused), process.Output.String())
	}
	var printed []string
	for line := range strings.Lines(process.Output.String()) {
		if strings.Contains(line, store.TextTreesRecoveryCommand) {
			printed = append(printed, line)
		}
	}
	if len(printed) != 1 || !strings.HasPrefix(printed[0], "text_trees is not partitioned") {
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
