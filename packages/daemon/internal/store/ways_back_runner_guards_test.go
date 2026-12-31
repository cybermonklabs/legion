package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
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

// TestTheRunnerRefusesEachDaemonBeforeItsFirstWrite holds a run to its first refusal of a daemon,
// before any statement it would write. The way back it selects raises a notice, which the runner
// prints as the server sends it (TestTheRunnerPrintsEachNoticeOfAWayBack), so the notice in the
// output says that the way back ran before the refusal, even though the rollback leaves the store
// as it was.
func TestTheRunnerRefusesEachDaemonBeforeItsFirstWrite(t *testing.T) {
	t.Parallel()
	const ran = "the way back of runner_noticing ran"
	for _, tc := range []struct {
		name, application, hold, says string
	}{
		{"a session named as a daemon's hold that holds no lock", "legion OTHER boot 7 pid 4242 host test", "", "project OTHER's daemon hold"},
		{"a session that holds a project's daemon lock", "psql", `select pg_advisory_lock(hashtextextended('legion.daemon:LEGION', 0))`, "project LEGION's daemon lock"},
		{"a session that holds a project's leader gate", "psql", `select pg_advisory_lock_shared(1208002, hashtext('LEGION'))`, "project LEGION's leader gate lock"},
		{"a session that holds the claim index build's lock", "psql", `select pg_advisory_lock(4849322681856246872)`, "the claim index build's lock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			execAll(t, st, `insert into leader (project, epoch) values ('LEGION', 1)`)
			noticing := plantWithTable(plantedVersion+1, "noticing", "runner_noticing", 2, "do $$ begin raise notice '"+ran+"'; end $$;")
			set := plantMigrations(t, st, noticing)
			daemon := sideSession(t, st, tc.application)
			if tc.hold != "" {
				if _, err := daemon.Exec(t.Context(), tc.hold); err != nil {
					t.Fatal(err)
				}
			}
			before := databaseState(t, st)
			result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
			if result.Code != waysback.ExitRefused || !strings.Contains(out, tc.says) {
				t.Fatalf("the runner exited %d, want 3 and a refusal that names %s", result.Code, tc.says)
			}
			if strings.Contains(out, ran) || strings.Contains(out, "ran the way back of") {
				t.Fatalf("the way back of %s ran before the runner refused the daemon", noticing.Name)
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
			}
		})
	}
}

// TestTheRunnerRefusesAStepItCannotRunBeforeAnyWayBackRuns plants a step the runner refuses below a
// valid way back that raises a notice. The valid way back is the newer one, so it would run first;
// its notice in the output would say that a way back ran before the refusal.
func TestTheRunnerRefusesAStepItCannotRunBeforeAnyWayBackRuns(t *testing.T) {
	t.Parallel()
	const ran = "the way back of runner_noticing ran"
	restore := plantedMigration(plantedVersion+1, "restore_only", "It carries no way back: a rollback past it needs the database restored from a backup taken before it applied.")
	restore.SQL += "create table runner_refused (id int);\n"
	for _, tc := range []struct {
		name    string
		refused migrations.Migration
		says    string
	}{
		{"an optional block", plantWithTable(plantedVersion+1, "optional", "runner_refused", 1, "-- Block A: once, only where no dump was taken."), "optional part"},
		{"an index built concurrently", plantWithTable(plantedVersion+1, "concurrent", "runner_refused", 1, "create index concurrently if not exists runner_refused_id on runner_refused (id);"), "CONCURRENTLY"},
		{"a project placeholder", plantWithTable(plantedVersion+1, "placeholder", "runner_refused", 1, "delete from runner_refused where id::text = '<PROJECT>';"), "<PROJECT>"},
		{"a header that asks for a restore", restore, "restored from a backup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			noticing := plantWithTable(plantedVersion+2, "noticing", "runner_noticing", 2, "do $$ begin raise notice '"+ran+"'; end $$;")
			set := plantMigrations(t, st, tc.refused, noticing)
			before := databaseState(t, st)
			result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
			if result.Code != waysback.ExitRefused || !strings.Contains(out, strings.TrimSuffix(tc.refused.Name, ".up.sql")) || !strings.Contains(out, tc.says) {
				t.Fatalf("the runner exited %d, want 3 and a refusal that names %s and says %q", result.Code, tc.refused.Name, tc.says)
			}
			if strings.Contains(out, ran) || strings.Contains(out, "ran the way back of") {
				t.Fatalf("the way back of %s ran before the runner refused %s", noticing.Name, tc.refused.Name)
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
			}
		})
	}
}

// TestTheRunnerRunsAKindsProcedureBeforeItDeletesTheRowsItLeaves gives attestation_record's
// procedure a body that only says how many rows of its kind it reads: the run's delete of the kind
// comes after the procedures, so the procedure reads the queued row, and the delete then takes it.
func TestTheRunnerRunsAKindsProcedureBeforeItDeletesTheRowsItLeaves(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	row := queueOutbox(t, st, "attestation_record", "LEGION-1", `{}`)
	const file = "attestation_record_way_back.sql"
	files := SQLFiles()
	files[file] = "do $$ begin raise notice 'attestation_record rows the procedure reads: %', (select count(*) from outbox where kind = 'attestation_record' and project = '<PROJECT>'); end $$;\n"
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t), file), SQLFiles: files})
	if result.Code != waysback.ExitDone {
		t.Fatalf("the runner exited %d, want 0", result.Code)
	}
	if !strings.Contains(out, "attestation_record rows the procedure reads: 1") {
		t.Fatal("the procedure of attestation_record did not read the queued row of its kind: the run deleted it before the procedure ran")
	}
	if queued(t, st, row) {
		t.Error("the attestation_record row that its procedure left is still queued after the run")
	}
}

func TestTheRunnerRefusesARowWhoseRuleNamesAProcedureThatDoesNotApply(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	row := queueOutbox(t, st, "attestation_record", "LEGION-1", `{}`)
	before := databaseState(t, st)
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t))})
	if result.Code != waysback.ExitRefused || !strings.Contains(out, "attestation_record") || !strings.Contains(out, "attestation_record_way_back.sql, which does not apply") {
		t.Fatalf("the runner exited %d, want 3 and a refusal of the attestation_record row whose procedure does not apply", result.Code)
	}
	if !queued(t, st, row) {
		t.Error("a refused run deleted the attestation_record row")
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

// newProjectBoot is the boot of a project the run's census never read, in the order of daemon.Run:
// the project's hold, the migrations, the leader epoch.
type newProjectBoot struct {
	reached atomic.Pointer[string]
	done    chan bootEnd
}

type bootEnd struct {
	applied int
	epoch   int64
	err     error
}

func startNewProjectBoot(t *testing.T, dsn, project string) *newProjectBoot {
	t.Helper()
	b := &newProjectBoot{done: make(chan bootEnd, 1)}
	b.at("the store's open")
	go func() {
		ctx := t.Context()
		newcomer, err := OpenGated(ctx, dsn, pg.Gate{Project: project}, nil)
		if err != nil {
			b.done <- bootEnd{err: err}
			return
		}
		defer newcomer.Close()
		b.at("the project's hold")
		hold, err := newcomer.TakeProject(ctx, project, ProjectLockOptions{})
		if err != nil {
			b.done <- bootEnd{err: err}
			return
		}
		defer func() { _ = hold.Release(context.Background()) }()
		b.at("the migrations")
		applied, err := newcomer.Migrate(ctx)
		if err != nil {
			b.done <- bootEnd{err: err}
			return
		}
		b.at("the leader epoch")
		epoch, err := newcomer.PG().TakeEpoch(ctx)
		b.done <- bootEnd{applied: applied, epoch: epoch.Epoch, err: err}
	}()
	return b
}

func (b *newProjectBoot) at(step string) { b.reached.Store(&step) }

func TestTheRunnerKeepsTheBootOfAProjectItNeverReadOffTheLedgerUntilItCommits(t *testing.T) {
	t.Parallel()
	t.Run("a project whose daemon starts after the run's last read", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		execAll(t, st, `insert into leader (project, epoch) values ('LEGION', 1)`)
		dsn := st.Pool().Config().ConnString()
		proxied, fault := testdb.CommitFaults(t, dsn)
		held, release := fault.HoldCommit("legion ways-back")
		type ran struct {
			result waysback.Result
			out    string
		}
		done := make(chan ran, 1)
		go func() {
			result, out := runTheRunner(t, st, waysback.Options{DSN: proxied,
				Manifest: runnerManifest(runnerVersions(t, func(v int) bool { return v != claimsBootRelaunchOwedVersion }))})
			done <- ran{result, out}
		}()
		testdb.Met(t, held)
		boot := startNewProjectBoot(t, dsn, "NEWP")
		var early *bootEnd
		testwait.Until(t, "the boot of NEWP to end, or to wait on the run's transaction", func() (bool, bool) {
			select {
			case end := <-boot.done:
				early = &end
				return true, true
			default:
			}
			waiting := rowsAsText(t, st, `select w.pid::text from pg_stat_activity w join pg_stat_activity r on r.pid = any(pg_blocking_pids(w.pid))
				where r.application_name = 'legion ways-back' and r.datname = current_database()`)
			return true, len(waiting) > 0
		})
		if early != nil {
			release()
			got := testwait.Receive(t, "the runner's result", done)
			t.Fatalf("while the run's commit waited, the boot of NEWP read the ledger, applied %d migrations and took leader epoch %d (%v); the run then exited %d: a daemon that starts before the commit writes on the ledger the run takes back",
				early.applied, early.epoch, early.err, got.result.Code)
		}
		t.Logf("while the run's commit waits, the boot of NEWP waits on the run at %s", *boot.reached.Load())
		if rows := rowsAsText(t, st, `select epoch::text from leader where project = 'NEWP'`); len(rows) > 0 {
			t.Fatalf("while the run's commit waited, the store holds NEWP's leader epoch %q", rows)
		}
		release()
		if got := testwait.Receive(t, "the runner's result", done); got.result.Code != waysback.ExitDone {
			t.Fatalf("the runner exited %d, want 0: the boot of NEWP took its hold after the run's last read", got.result.Code)
		}
		end := testwait.Receive(t, "the end of the boot of NEWP", boot.done)
		if end.err != nil {
			t.Fatalf("the boot of NEWP after the run's commit: %v", end.err)
		}
		if end.applied != 1 {
			t.Errorf("the boot of NEWP applied %d migrations after the run's commit, want 1, the one the run took back: it read the ledger before that commit", end.applied)
		}
	})

	t.Run("a session that holds a lock on the ledger", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := migratedStore(t)
		reader := sideSession(t, st, "a reader of the ledger")
		tx, err := reader.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `select count(*) from schema_version`); err != nil {
			t.Fatal(err)
		}
		before := databaseState(t, st)
		result, out := runTheRunner(t, st, waysback.Options{
			Manifest: runnerManifest(runnerVersions(t, func(v int) bool { return v != claimsBootRelaunchOwedVersion }))})
		if result.Code != waysback.ExitRefused || !strings.Contains(out, "a reader of the ledger") || !strings.Contains(out, "schema_version") {
			t.Fatalf("with a session that holds a lock on schema_version the runner exited %d, want 3 and a refusal that names schema_version and the session", result.Code)
		}
		if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
			t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
		}
	})
}

// sequenceStates reads the state of each sequence of the store's schema.
func sequenceStates(t *testing.T, st *Store) []string {
	t.Helper()
	var states []string
	for _, name := range rowsAsText(t, st, `select relname::text from pg_class where relkind = 'S' and relnamespace = current_schema()::regnamespace order by 1`) {
		states = append(states, rowsAsText(t, st, `select $1::text || ' ' || last_value || ' ' || is_called from `+pgx.Identifier{name}.Sanitize(), name)...)
	}
	if len(states) == 0 {
		t.Fatal("UNKNOWN: the store holds no sequence, so the test reads nothing")
	}
	return states
}

func TestTheRunnerTakesBackWhatItsStatementsDidToASequenceWhereItRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refuses bool
	}{
		{name: "a way back that refuses after them", refuses: true},
		{name: "control: a way back that commits them"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			execAll(t, st, `create sequence runner_probe`, `select setval('runner_probe', 8)`,
				`create table runner_serial (id bigserial primary key, note text)`, `insert into runner_serial (note) values ('before the run')`,
				`create table runner_identity (id bigint generated always as identity, note text)`, `insert into runner_identity (note) values ('before the run')`)
			statements := []string{
				`select pg_catalog."setval"('runner_probe', 9);`,
				`select "nextval"('runner_probe');`,
				`select nextval('runner_probe');`,
				`insert into runner_serial (note) values ('the way back');`,
				`insert into runner_identity (note) values ('the way back');`,
			}
			if tc.refuses {
				statements = append(statements, `do $$ begin raise exception using errcode = 'LGW96', message = 'the way back refuses'; end $$;`)
			}
			set := plantMigrations(t, st, plantWithTable(plantedVersion+1, "sequences", "runner_sequenced", 1, statements...))
			sequences, before := sequenceStates(t, st), databaseState(t, st)
			result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
			if !tc.refuses {
				if result.Code != waysback.ExitDone {
					t.Fatalf("the runner exited %d, want 0", result.Code)
				}
				got := slices.DeleteFunc(sequenceStates(t, st), func(s string) bool { return !strings.HasPrefix(s, "runner_") })
				if want := []string{"runner_identity_id_seq 2 true", "runner_probe 11 true", "runner_serial_id_seq 2 true"}; !slices.Equal(got, want) {
					t.Fatalf("after a committed run the sequences stand at %q, want %q: the way back's statements ran on them", got, want)
				}
				return
			}
			if result.Code != waysback.ExitRefused || !strings.Contains(out, "LGW96") {
				t.Fatalf("the runner exited %d, want 3 and the way back's refusal LGW96", result.Code)
			}
			if got := sequenceStates(t, st); !slices.Equal(got, sequences) {
				t.Errorf("a refused run left the sequences at %q, want %q as before it", got, sequences)
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
			}
		})
	}
}

// TestTheRunnerRefusesASequenceItCannotHold refuses, by name, a sequence whose changes the run cannot
// make changes of its transaction: one another session holds, and one of a role that the run's role
// is no member of.
func TestTheRunnerRefusesASequenceItCannotHold(t *testing.T) {
	t.Parallel()
	t.Run("a sequence another session draws from", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := migratedStore(t)
		execAll(t, st, `create sequence runner_drawn`)
		set := plantMigrations(t, st, plantWithTable(plantedVersion+1, "drawn", "runner_drawn_rows", 1))
		drawer, err := sideSession(t, st, "a session that draws from runner_drawn").Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = drawer.Rollback(context.Background()) })
		// nextval holds the sequence until the drawer's transaction ends.
		if _, err := drawer.Exec(ctx, `select nextval('runner_drawn')`); err != nil {
			t.Fatal(err)
		}
		before := databaseState(t, st)
		result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
		if result.Code != waysback.ExitRefused || !strings.Contains(out, "another session holds sequence runner_drawn") {
			t.Fatalf("while another session draws from runner_drawn the runner exited %d, want 3 and a refusal that names runner_drawn", result.Code)
		}
		if strings.Contains(out, "ran the way back of") {
			t.Fatal("a way back ran before the runner refused the sequence it could not hold")
		}
		if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
			t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
		}
	})
	t.Run("a sequence of a role the run's role is no member of", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		set := plantMigrations(t, st, plantWithTable(plantedVersion+1, "stranger", "runner_stranger_rows", 1))
		names := make([]string, 3)
		for i, prefix := range []string{"ways_back_runner", "ways_back_stranger", "login"} {
			name, err := testdb.RandomName(prefix)
			if err != nil {
				t.Fatal(err)
			}
			names[i] = name
		}
		login, stranger, password := names[0], names[1], names[2]
		// The cleanup runs before migratedStore's drops the database, which holds the roles' grants
		// and the stranger's sequence.
		t.Cleanup(func() {
			for _, sql := range []string{`drop owned by ` + login + `, ` + stranger, `drop role ` + login, `drop role ` + stranger} {
				if _, err := st.Pool().Exec(context.Background(), sql); err != nil {
					t.Errorf("%s: %v", sql, err)
				}
			}
		})
		// The run's role reads and locks the tables, as a run that refuses before its first write
		// does; it can draw from one sequence, which another role owns.
		execAll(t, st, `create role `+login+` login nosuperuser nobypassrls password '`+password+`'`,
			`create role `+stranger+` nologin`,
			`grant usage on schema public to `+login,
			`grant select, update, delete on all tables in schema public to `+login,
			`create sequence runner_stranger_seq`,
			`alter sequence runner_stranger_seq owner to `+stranger,
			`grant usage on sequence runner_stranger_seq to `+login)
		config := st.Pool().Config().ConnConfig
		dsn := fmt.Sprintf("host=%s port=%d dbname=%s user=%s password=%s sslmode=disable", config.Host, config.Port, config.Database, login, password)
		before := databaseState(t, st)
		result, out := runTheRunner(t, st, waysback.Options{DSN: dsn, Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
		if want := "sequence runner_stranger_seq belongs to role " + stranger; result.Code != waysback.ExitRefused || !strings.Contains(out, want) {
			t.Fatalf("the runner exited %d, want 3 and the refusal %q", result.Code, want)
		}
		if strings.Contains(out, "ran the way back of") {
			t.Fatal("a way back ran before the runner refused the sequence it cannot alter")
		}
		if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
			t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
		}
	})
}

// admissionBlockersVersion carries no way back, and NoWayBack keeps it.
const admissionBlockersVersion = 20261229081038

func TestTheRunnerWritesNothingWhereEachMigrationItSelectsStaysRecorded(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	execAll(t, st, `insert into leader (project, epoch, boot) values ('LEGION', 4, 41), ('OTHER', 2, null)`)
	before := databaseState(t, st)
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, func(v int) bool { return v != admissionBlockersVersion }))})
	if result.Code != waysback.ExitDone {
		t.Fatalf("the runner exited %d, want 0", result.Code)
	}
	if got := selectedNames(result); !slices.Equal(got, []string{"20261229081038_admission_blockers"}) || len(result.Procedures)+len(result.Deleted) > 0 {
		t.Fatalf("UNKNOWN: the run selected %q with procedures %v and deletes %v, want 20261229081038_admission_blockers alone: the test's premise does not hold", got, result.Procedures, result.Deleted)
	}
	if !slices.Equal(result.Kept, []int{admissionBlockersVersion}) {
		t.Errorf("the run reports %v as staying recorded, want [%d]", result.Kept, admissionBlockersVersion)
	}
	if strings.Contains(out, "committed") {
		t.Errorf("the output says the run committed, though it had nothing to write")
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("a run with nothing to write changed the store: extra %q; missing %q", extra, missing)
	}
}
