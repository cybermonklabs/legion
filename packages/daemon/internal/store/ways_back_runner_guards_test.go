package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/waysback"
)

func TestTheRunnerUndoesEveryWriteWhenAProcedureRaises(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	legion := queueOutbox(t, st, "state_change", "LEGION", fmt.Sprintf(generationOnly, "LEGION"))
	gateway := queueOutbox(t, st, "gateway_class", "LEGION-1", `{}`)
	files := SQLFiles()
	// generation_way_back.sql runs first, by its name, and deletes LEGION's generation-only change.
	files["stalled_merge_way_back.sql"] = "do $$ begin raise exception using errcode = 'LGW98', message = 'the procedure refuses'; end $$;\n"
	before := databaseState(t, st)
	result, out := runTheRunner(t, st, waysback.Options{
		Manifest: runnerManifest(belowTaskway(t), "generation_way_back.sql", "stalled_merge_way_back.sql"),
		SQLFiles: files,
	})
	if result.Code != waysback.ExitRefused || !strings.Contains(out, "stalled_merge_way_back.sql") || !strings.Contains(out, "LGW98") {
		t.Fatalf("the runner exited %d, want 3 and a refusal that names stalled_merge_way_back.sql and its SQLSTATE LGW98", result.Code)
	}
	if strings.Contains(out, "committed") {
		t.Errorf("the output says the run committed")
	}
	if !queued(t, st, legion) || !queued(t, st, gateway) {
		t.Errorf("after the refusal LEGION's state change queued %t and the gateway_class row queued %t, want both", queued(t, st, legion), queued(t, st, gateway))
	}
	if !slices.Contains(rowsAsText(t, st, `select version::text from schema_version`), "20261230032324") {
		t.Error("a refused run took 20261230032324 back")
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("a procedure's refusal kept a change of the run: extra %q; missing %q", extra, missing)
	}
}

func TestTheRunnerDeletesTheQueuedRowsOfTheNamedProjectsAlone(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	legion := queueOutbox(t, st, "gateway_class", "LEGION-1", `{}`)
	other := queueOutbox(t, st, "gateway_class", "OTHER-1", `{}`)
	bare := queueOutbox(t, st, "gateway_class", "OTHER", `{}`)
	o := waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Projects: []string{"LEGION"}}
	o.Plan = true
	if result, _ := runTheRunner(t, st, o); result.Code != waysback.ExitDone || result.Deleted["gateway_class"] != 1 {
		t.Fatalf("the plan for LEGION exited %d and counts %v to delete, want 0 and LEGION's 1 gateway_class row", result.Code, result.Deleted)
	}
	o.Plan = false
	result, _ := runTheRunner(t, st, o)
	if result.Code != waysback.ExitDone || result.Deleted["gateway_class"] != 1 {
		t.Fatalf("the run for LEGION exited %d and deleted %v, want 0 and LEGION's 1 gateway_class row", result.Code, result.Deleted)
	}
	if queued(t, st, legion) || !queued(t, st, other) || !queued(t, st, bare) {
		t.Fatalf("after the run for LEGION: LEGION-1 queued %t, want false; OTHER-1 queued %t and OTHER queued %t, want true",
			queued(t, st, legion), queued(t, st, other), queued(t, st, bare))
	}
}

func TestTheRunnerRefusesAProjectKeyItWouldPutIntoSQL(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	execAll(t, st, `insert into leader (project, epoch) values ('LEGION', 1), ('A-B', 1)`)
	legion := queueOutbox(t, st, "state_change", "LEGION", fmt.Sprintf(generationOnly, "LEGION"))
	before := databaseState(t, st)
	for _, plan := range []bool{true, false} {
		result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t), "generation_way_back.sql"), Plan: plan})
		if result.Code != waysback.ExitRefused || !strings.Contains(out, `"A-B"`) || !strings.Contains(out, "does not put into SQL") {
			t.Fatalf("plan %t: the runner exited %d, want 3 and a refusal of the project key \"A-B\" that a procedure would put into SQL", plan, result.Code)
		}
	}
	if !queued(t, st, legion) {
		t.Error("a refused run deleted LEGION's state change")
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
	}
	// No procedure puts a key into SQL here: the locks and the fence take the key as a parameter.
	if result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t))}); result.Code != waysback.ExitDone {
		t.Fatalf("with no procedure to run the runner exited %d, want 0", result.Code)
	}
}

func TestTheRunnerRefusesAProjectFlagItCannotHonour(t *testing.T) {
	t.Parallel()
	t.Run("a project named beside a way back that every project shares", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		execAll(t, st, `insert into leader (project, epoch) values ('LEGION', 1), ('OTHER', 1)`)
		before := databaseState(t, st)
		for _, plan := range []bool{true, false} {
			result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t)), Projects: []string{"LEGION"}, Plan: plan})
			if result.Code != waysback.ExitRefused || !strings.Contains(out, "leave --project out") || !strings.Contains(out, "OTHER") {
				t.Fatalf("plan %t: the runner exited %d, want 3 and a refusal that names OTHER and asks to leave --project out", plan, result.Code)
			}
		}
		if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
			t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
		}
	})
	t.Run("a project flag that is no project key", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		for _, plan := range []bool{true, false} {
			result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Projects: []string{"A-B"}, Plan: plan})
			if result.Code != waysback.ExitRefused || !strings.Contains(out, `"A-B"`) || !strings.Contains(out, "is no project key") {
				t.Fatalf("plan %t: the runner exited %d, want 3 and a refusal of --project \"A-B\"", plan, result.Code)
			}
		}
	})
}

func TestTheRunnerRefusesALockHeldByASessionItCannotSee(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	execAll(t, st, `insert into leader (project, epoch) values ('LEGION', 1)`)
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	gid := "ways-back-test-" + hex.EncodeToString(suffix[:])
	prepared := sideSession(t, st, "a transaction the test prepares")
	for _, sql := range []string{`begin`, `select pg_advisory_xact_lock(hashtextextended('legion.daemon:LEGION', 0))`, `prepare transaction '` + gid + `'`} {
		if _, err := prepared.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// This cleanup runs before migratedStore's drops the database, which a prepared transaction holds.
	t.Cleanup(func() {
		if _, err := st.Pool().Exec(context.Background(), `rollback prepared '`+gid+`'`); err != nil {
			t.Errorf("roll the prepared transaction back: %v", err)
		}
	})
	before := databaseState(t, st)
	for _, plan := range []bool{true, false} {
		result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t)), Plan: plan})
		if result.Code != waysback.ExitRefused || !strings.Contains(out, "LEGION") || !strings.Contains(out, "cannot see") {
			t.Fatalf("plan %t: with LEGION's lock held by a prepared transaction the runner exited %d, want 3 and a refusal that names LEGION and a holder it cannot see", plan, result.Code)
		}
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
	}
}

// runWaitingOnTheGate starts a run whose way back waits on the test's advisory lock 4242, and returns
// once it waits there, with what to call to end the wait and read the run's result.
func runWaitingOnTheGate(t *testing.T, st *Store) func() (waysback.Result, string) {
	t.Helper()
	ctx := t.Context()
	gate := sideSession(t, st, "the test's gate")
	if _, err := gate.Exec(ctx, `select pg_advisory_lock(4242)`); err != nil {
		t.Fatal(err)
	}
	set := plantMigrations(t, st, plantWithTable(plantedVersion+1, "waits", "runner_waits", 1, "select pg_advisory_xact_lock(4242);"))
	type ran struct {
		result waysback.Result
		out    string
	}
	done := make(chan ran, 1)
	go func() {
		result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
		done <- ran{result, out}
	}()
	testwait.Until(t, "the way back to wait on the test's gate", func() (bool, bool) {
		waiting := rowsAsText(t, st, `select 'waits' from pg_locks where locktype = 'advisory' and not granted and classid = 0 and objid = 4242 and objsubid = 1
			and database = (select oid from pg_database where datname = current_database())`)
		return true, len(waiting) == 1
	})
	return func() (waysback.Result, string) {
		t.Helper()
		if _, err := gate.Exec(ctx, `select pg_advisory_unlock(4242)`); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-done:
			return got.result, got.out
		case <-testwait.Context(t).Done():
			t.Fatal("the runner did not return")
			return waysback.Result{}, ""
		}
	}
}

func TestTheRunnerHoldsEachLockOfADaemonUntilItCommits(t *testing.T) {
	t.Parallel()
	t.Run("the locks of each project and the claim index build", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := migratedStore(t)
		execAll(t, st, `insert into leader (project, epoch) values ('LEGION', 1), ('OTHER', 1)`)
		finish := runWaitingOnTheGate(t, st)
		probe := sideSession(t, st, "a daemon that starts")
		tx, err := probe.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, project := range []string{"LEGION", "OTHER"} {
			for lock, sql := range map[string]string{
				"daemon":      `select pg_try_advisory_xact_lock(hashtextextended('legion.daemon:' || $1::text, 0))`,
				"leader gate": `select pg_try_advisory_xact_lock_shared(1208002, hashtext($1::text))`,
			} {
				var took bool
				if err := tx.QueryRow(ctx, sql, project).Scan(&took); err != nil {
					t.Fatal(err)
				}
				if took {
					t.Errorf("while the ways back run another session took project %s's %s lock", project, lock)
				}
			}
		}
		var took bool
		if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(4849322681856246872)`).Scan(&took); err != nil {
			t.Fatal(err)
		}
		if took {
			t.Error("while the ways back run another session took the claim index build's lock")
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if result, _ := finish(); result.Code != waysback.ExitDone {
			t.Fatalf("the runner exited %d, want 0", result.Code)
		}
	})

	t.Run("a project that appears while the ways back run", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		execAll(t, st, `insert into leader (project, epoch) values ('LEGION', 1)`)
		finish := runWaitingOnTheGate(t, st)
		execAll(t, st, `insert into leader (project, epoch) values ('LATE', 1)`)
		result, out := finish()
		if result.Code != waysback.ExitRefused || !strings.Contains(out, "LATE") {
			t.Fatalf("with project LATE written during the run the runner exited %d, want 3 and a refusal naming LATE", result.Code)
		}
		if !slices.Equal(rowsAsText(t, st, `select count(*)::text from runner_waits`), []string{"1"}) {
			t.Fatal("the refused run kept its way back's drop of runner_waits")
		}
	})

	t.Run("a daemon of a project the run holds that names its hold while the ways back run", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		execAll(t, st, `insert into leader (project, epoch) values ('LEGION', 1)`)
		finish := runWaitingOnTheGate(t, st)
		// The run holds LEGION's locks, so this session can only name itself; the census still reads
		// LEGION, so the refusal comes from the second read of the daemons alone.
		sideSession(t, st, "legion LEGION boot 2 pid 7 host test")
		result, out := finish()
		if result.Code != waysback.ExitRefused || !strings.Contains(out, "started while the ways back ran") || !strings.Contains(out, "legion LEGION boot 2") {
			t.Fatalf("with a hold session of LEGION named during the run the runner exited %d, want 3 and a refusal of the daemon that started", result.Code)
		}
		if !slices.Equal(rowsAsText(t, st, `select count(*)::text from runner_waits`), []string{"1"}) {
			t.Fatal("the refused run kept its way back's drop of runner_waits")
		}
	})
}

func TestTheRunnerRefusesACommitThatPostgreSQLRefuses(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	set := plantMigrations(t, st, plantWithTable(plantedVersion+1, "deferred", "runner_deferred", 1,
		"create table runner_deferred_parent (id int primary key);",
		"create table runner_deferred_child (id int references runner_deferred_parent deferrable initially deferred);",
		"insert into runner_deferred_child values (1);"))
	before := databaseState(t, st)
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
	if result.Code != waysback.ExitRefused || !strings.Contains(out, "the commit refused") || !strings.Contains(out, "23503") {
		t.Fatalf("with a deferred foreign key that the commit refuses the runner exited %d, want 3 and a refusal of the commit with SQLSTATE 23503", result.Code)
	}
	if !strings.Contains(out, "changed nothing") {
		t.Error("the output does not say that the refused commit changed nothing")
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("a refused commit kept a change of the run: extra %q; missing %q", extra, missing)
	}
}
