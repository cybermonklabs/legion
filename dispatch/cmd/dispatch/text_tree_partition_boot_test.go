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

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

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
	tries := &storetest.StatementArgsRecorder{}
	result := startBootEnsure(storetest.TracedStore(t, database, tries), version)
	testwait.UntilBeforeAnswer(t, "the boot to try the held partition key a third time, after two refusals", "the boot's ensure", result, func() (int, bool) {
		tried := len(tries.Matching("pg_try_advisory_lock"))
		return tried, tried >= 3
	})
	if textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has an attached partition of version %d while another session holds the partition key", version)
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
	if err := database.EnsureMeaningVectorPartitions(testwait.Context(t)); err != nil {
		t.Fatalf("set the meaning-vector partitions' settings: %v", err)
	}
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
	if process.loggedLine(gateOpenedLine) {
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
	fillStarted := logLine(textTreeFillStartLine)
	process.awaitLoggedLine(t, fillStarted)
	testwait.Until(t, "the fill to make the partition of this version", func() (bool, bool) {
		made := textTreePartitionOf(t, database, version)
		return made, made
	})
	process.awaitLinesQueuedSoFar(t)
	if gate, start := process.logIndex(gateOpenedLine), process.logIndex(fillStarted); gate < 0 || start < gate {
		t.Errorf("the display tree fill started at line %d of the log and the readiness gate opened at line %d; want the start after the gate", start, gate)
	}
	if n := len(process.linesMatching(fillStarted)); n != 1 {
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
	refused := process.linesMatching(logLine("dispatch: text_trees is not partitioned; refusing to start"))
	if len(refused) != 1 {
		t.Fatalf("the process wrote %d refusal lines, want one:\n%s", len(refused), process.Output.String())
	}
	const causeBegins = "text_trees is not partitioned (relkind "
	if cause, _ := refused[0].Field("error"); !strings.HasPrefix(cause, causeBegins) || !strings.Contains(cause, "Run release ") {
		t.Errorf("the refusal's error is\n%s\nwant it to name the release to run first", cause)
	}
	if written := strings.Count(process.Output.String(), causeBegins); written != 1 {
		t.Errorf("the process wrote the refusal's cause %d times, want it in the log line alone:\n%s", written, process.Output.String())
	}
	var kind string
	if err := database.Pool.QueryRow(ctx, `select relkind::text from pg_class where oid = 'public.text_trees'::regclass`).Scan(&kind); err != nil {
		t.Fatal(err)
	}
	if kind != "r" {
		t.Errorf("text_trees is of kind %q after the refused boot, want the plain table r", kind)
	}
}
