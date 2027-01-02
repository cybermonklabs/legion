package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/waysback"
)

func TestTheRunnerUndoesEveryWriteWhenAProcedureRaises(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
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
	st := runnerStore(t)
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
	st := runnerStore(t)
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
		st := runnerStore(t)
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
		st := runnerStore(t)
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
	st := runnerStore(t)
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
			st := runnerStore(t)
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
			st := runnerStore(t)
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
	st := runnerStore(t)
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
	st := runnerStore(t)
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
		st := runnerStore(t)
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
		st := runnerStore(t)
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
		st := runnerStore(t)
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
	st := runnerStore(t)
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
		st := runnerStore(t)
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
		st := runnerStore(t)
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

	t.Run("a session that holds the ledger in access exclusive mode", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := runnerStore(t)
		// Every read of schema_version waits on the holder, so the test reads the store before the
		// holder takes the ledger and after it lets the ledger go.
		before := databaseState(t, st)
		holder := sideSession(t, st, "a maintainer of the ledger")
		tx, err := holder.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `lock table schema_version in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		// A store sets no lock_timeout, so a run that reads the ledger after its refusal waits until
		// the holder ends; the deadline ends such a run instead.
		within, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		result, out := runTheRunnerWithin(within, t, st, waysback.Options{
			Manifest: runnerManifest(runnerVersions(t, func(v int) bool { return v != claimsBootRelaunchOwedVersion }))})
		if !strings.Contains(out, "a maintainer of the ledger") || !strings.Contains(out, "schema_version") {
			t.Fatalf("with a session that holds schema_version in access exclusive mode the runner exited %d and printed no refusal that names schema_version and the session: it waited on that session after it found it", result.Code)
		}
		if result.Code != waysback.ExitRefused {
			t.Fatalf("with a session that holds schema_version in access exclusive mode the runner exited %d, want 3", result.Code)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
			t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
		}
	})

	t.Run("a prepared transaction that holds a lock on the ledger", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := runnerStore(t)
		var suffix [6]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			t.Fatal(err)
		}
		gid := "ways-back-ledger-" + hex.EncodeToString(suffix[:])
		prepared := sideSession(t, st, "a transaction the test prepares")
		for _, sql := range []string{`begin`, `select count(*) from schema_version`, `prepare transaction '` + gid + `'`} {
			if _, err := prepared.Exec(ctx, sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		// This cleanup runs before migratedStore's drops the database, which a prepared transaction
		// holds.
		t.Cleanup(func() {
			if _, err := st.Pool().Exec(context.Background(), `rollback prepared '`+gid+`'`); err != nil {
				t.Errorf("roll the prepared transaction back: %v", err)
			}
		})
		before := databaseState(t, st)
		within, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		result, out := runTheRunnerWithin(within, t, st, waysback.Options{
			Manifest: runnerManifest(runnerVersions(t, func(v int) bool { return v != claimsBootRelaunchOwedVersion }))})
		if result.Code != waysback.ExitRefused || !strings.Contains(out, gid) {
			t.Fatalf("with a prepared transaction that holds a lock on schema_version the runner exited %d, want 3 and a refusal that names the prepared transaction %s", result.Code, gid)
		}
		if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
			t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
		}
	})

	t.Run("a session that waits for the ledger behind one that holds it", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := runnerStore(t)
		// A read of schema_version waits behind the waiter, so the test reads the store before the
		// waiter asks for the ledger and after both sessions let it go.
		before := databaseState(t, st)
		reader, err := sideSession(t, st, "a reader of the ledger").Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reader.Rollback(context.Background()) }()
		if _, err := reader.Exec(ctx, `select count(*) from schema_version`); err != nil {
			t.Fatal(err)
		}
		waiter, err := sideSession(t, st, "a session that waits for the ledger").Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		locked := make(chan error, 1)
		go func() {
			_, err := waiter.Exec(ctx, `lock table schema_version in access exclusive mode`)
			locked <- err
		}()
		testwait.Until(t, "the waiter to wait for schema_version", func() (bool, bool) {
			return true, len(rowsAsText(t, st, `select l.pid::text from pg_locks l join pg_stat_activity a on a.pid = l.pid
				where a.application_name = 'a session that waits for the ledger' and l.relation = 'schema_version'::regclass and not l.granted`)) > 0
		})
		within, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		result, out := runTheRunnerWithin(within, t, st, waysback.Options{
			Manifest: runnerManifest(runnerVersions(t, func(v int) bool { return v != claimsBootRelaunchOwedVersion }))})
		if result.Code != waysback.ExitRefused || !strings.Contains(out, "a reader of the ledger") {
			t.Errorf("with a reader that holds schema_version the runner exited %d, want 3 and a refusal that names the reader", result.Code)
		}
		if strings.Contains(out, "a session that waits for the ledger") {
			t.Errorf("the refusal names the session that waits for schema_version as a session that holds it")
		}
		if err := reader.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the waiter's lock of schema_version", locked); err != nil {
			t.Fatal(err)
		}
		if err := waiter.Rollback(ctx); err != nil {
			t.Fatal(err)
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
			st := runnerStore(t)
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

// TestTheRunnerHoldsTheSequencesOfARunWhereOnlyAProcedureRuns runs a procedure and no way back: the
// run writes, so it holds every sequence of the database as a run with a way back does.
func TestTheRunnerHoldsTheSequencesOfARunWhereOnlyAProcedureRuns(t *testing.T) {
	t.Parallel()
	const file = "attestation_record_way_back.sql"
	for _, tc := range []struct {
		name      string
		procedure string
		// busy, where it is set, has another session draw from runner_probe in an open transaction.
		busy bool
		code int
		says string
	}{
		{name: "a procedure that draws from sequences and then raises", code: waysback.ExitRefused, says: "LGW95",
			procedure: "select nextval('runner_probe');\ninsert into runner_serial (note) values ('<PROJECT>');\n" +
				"do $$ begin raise exception using errcode = 'LGW95', message = 'the procedure refuses'; end $$;\n"},
		{name: "control: a procedure that draws from sequences and commits", code: waysback.ExitDone,
			procedure: "select nextval('runner_probe');\ninsert into runner_serial (note) values ('<PROJECT>');\n"},
		{name: "a sequence another session draws from", busy: true, code: waysback.ExitRefused, says: "another session holds sequence runner_probe",
			procedure: "insert into runner_serial (note) values ('<PROJECT>');\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := runnerStore(t)
			execAll(t, st, `create sequence runner_probe`, `select setval('runner_probe', 8)`,
				`create table runner_serial (id bigserial primary key, note text)`, `insert into runner_serial (note) values ('before the run')`)
			if tc.busy {
				drawer, err := sideSession(t, st, "a session that draws from runner_probe").Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = drawer.Rollback(context.Background()) })
				if _, err := drawer.Exec(ctx, `select nextval('runner_probe')`); err != nil {
					t.Fatal(err)
				}
			}
			files := SQLFiles()
			files[file] = tc.procedure
			sequences, before := sequenceStates(t, st), databaseState(t, st)
			result, out := runTheRunner(t, st, waysback.Options{SQLFiles: files, Projects: []string{"LEGION"},
				Manifest: runnerManifest(runnerVersions(t, everyVersion), file)})
			if len(result.Selected) > 0 || len(result.Procedures) != 1 {
				t.Fatalf("UNKNOWN: the run selected %d migrations and %d procedures, want none and %s alone: the test's premise does not hold", len(result.Selected), len(result.Procedures), file)
			}
			if result.Code != tc.code || !strings.Contains(out, tc.says) {
				t.Fatalf("the runner exited %d, want %d and %q", result.Code, tc.code, tc.says)
			}
			if tc.code == waysback.ExitDone {
				got := slices.DeleteFunc(sequenceStates(t, st), func(s string) bool { return !strings.HasPrefix(s, "runner_") })
				if want := []string{"runner_probe 9 true", "runner_serial_id_seq 2 true"}; !slices.Equal(got, want) {
					t.Fatalf("after a committed run the sequences stand at %q, want %q: the procedure's statements ran on them", got, want)
				}
				return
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
// is no member of, whatever the grants of the run's role on it.
func TestTheRunnerRefusesASequenceItCannotHold(t *testing.T) {
	t.Parallel()
	t.Run("a sequence another session draws from", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		st := runnerStore(t)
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
	for _, tc := range []struct {
		name string
		// objects makes the stranger's sequence, and what lets the run's role reach it.
		objects  func(stranger, login string) []string
		sequence string
		// reach, where it is set, draws from the sequence as the run's role, which holds no grant on it.
		reach string
		// writesNothing selects a run where only a migration that stays recorded remains: it writes
		// nothing, so no sequence can change, and the run must not refuse one.
		writesNothing bool
	}{
		{
			name: "a sequence of a role the run's role is no member of",
			objects: func(stranger, login string) []string {
				return []string{`create sequence runner_stranger_seq`, `alter sequence runner_stranger_seq owner to ` + stranger,
					`grant usage on sequence runner_stranger_seq to ` + login}
			},
			sequence: "runner_stranger_seq",
		},
		{
			name: "the identity of another role's table that the run's role can insert into",
			objects: func(stranger, login string) []string {
				return []string{`create table runner_stranger_identity (id bigint generated always as identity, note text)`,
					`alter table runner_stranger_identity owner to ` + stranger, `grant insert on runner_stranger_identity to ` + login}
			},
			sequence: "runner_stranger_identity_id_seq",
			reach:    `insert into runner_stranger_identity (note) values ('drawn by the run''s role')`,
		},
		{
			name: "a sequence that another role's security definer function draws from",
			objects: func(stranger, login string) []string {
				return []string{`create sequence runner_definer_seq`, `alter sequence runner_definer_seq owner to ` + stranger,
					`create function runner_definer_draw() returns bigint language sql security definer as $$ select nextval('runner_definer_seq') $$`,
					`alter function runner_definer_draw() owner to ` + stranger,
					`revoke execute on function runner_definer_draw() from public`, `grant execute on function runner_definer_draw() to ` + login}
			},
			sequence: "runner_definer_seq",
			reach:    `select runner_definer_draw()`,
		},
		{
			name: "a sequence of a role the run's role is no member of, in a run that writes nothing",
			objects: func(stranger, login string) []string {
				return []string{`create sequence runner_stranger_seq`, `alter sequence runner_stranger_seq owner to ` + stranger,
					`grant usage on sequence runner_stranger_seq to ` + login}
			},
			sequence:      "runner_stranger_seq",
			writesNothing: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := runnerStore(t)
			// A run that writes nothing plants no migration: the store would record a version that
			// this release does not hold, and the run would refuse it.
			o := waysback.Options{Manifest: runnerManifest(runnerVersions(t, func(v int) bool { return v != admissionBlockersVersion }))}
			if !tc.writesNothing {
				o = waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)),
					Migrations: plantMigrations(t, st, plantWithTable(plantedVersion+1, "stranger", "runner_stranger_rows", 1))}
			}
			names := make([]string, 3)
			for i, prefix := range []string{"ways_back_runner", "ways_back_stranger", "login"} {
				name, err := testdb.RandomName(prefix)
				if err != nil {
					t.Fatal(err)
				}
				names[i] = name
			}
			login, stranger, password := names[0], names[1], names[2]
			// The cleanup runs before migratedStore's drops the database, which holds the roles'
			// grants and the stranger's objects.
			t.Cleanup(func() {
				for _, sql := range []string{`drop owned by ` + login + `, ` + stranger, `drop role ` + login, `drop role ` + stranger} {
					if _, err := st.Pool().Exec(context.Background(), sql); err != nil {
						t.Errorf("%s: %v", sql, err)
					}
				}
			})
			// The run's role reads and locks the tables, as a run that refuses before its first
			// write does; it reaches one sequence, which another role owns.
			execAll(t, st, append([]string{`create role ` + login + ` login nosuperuser nobypassrls password '` + password + `'`,
				`create role ` + stranger + ` nologin`,
				`grant usage on schema public to ` + login,
				`grant select, update, delete on all tables in schema public to ` + login}, tc.objects(stranger, login)...)...)
			if owner := rowsAsText(t, st, `select pg_get_userbyid(relowner)::text from pg_class where oid = $1::text::regclass`, tc.sequence); !slices.Equal(owner, []string{stranger}) {
				t.Fatalf("UNKNOWN: %s belongs to %q, want %s: the test's premise does not hold", tc.sequence, owner, stranger)
			}
			config := st.Pool().Config().ConnConfig
			dsn := fmt.Sprintf("host=%s port=%d dbname=%s user=%s password=%s sslmode=disable", config.Host, config.Port, config.Database, login, password)
			if tc.reach != "" {
				if granted := rowsAsText(t, st, `select (has_sequence_privilege($1::name, $2::text, 'USAGE') or has_sequence_privilege($1::name, $2::text, 'UPDATE'))::text`, login, tc.sequence); !slices.Equal(granted, []string{"false"}) {
					t.Fatalf("UNKNOWN: the run's role holds a grant on %s (%q): the test's premise, a sequence it reaches with no grant, does not hold", tc.sequence, granted)
				}
				conn, err := pgx.Connect(ctx, dsn)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close(context.Background()) }()
				tx, err := conn.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, tc.reach); err != nil {
					t.Fatalf("UNKNOWN: the run's role cannot draw from %s with %q: %v", tc.sequence, tc.reach, err)
				}
				if err := tx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if called := rowsAsText(t, st, `select is_called::text from `+tc.sequence); !slices.Equal(called, []string{"true"}) {
					t.Fatalf("UNKNOWN: the rolled-back draw of the run's role left %s uncalled (%q): the test's premise does not hold", tc.sequence, called)
				}
			}
			before := databaseState(t, st)
			o.DSN = dsn
			result, out := runTheRunner(t, st, o)
			want := "sequence " + tc.sequence + " belongs to role " + stranger
			if tc.writesNothing {
				if result.Code != waysback.ExitDone || strings.Contains(out, "belongs to role") || !strings.Contains(out, "nothing to write") {
					t.Fatalf("a run that writes nothing exited %d, want 0 with nothing to write and no refusal of a sequence: no sequence can change in it", result.Code)
				}
				if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
					t.Fatalf("a run with nothing to write changed the store: extra %q; missing %q", extra, missing)
				}
				return
			}
			if !strings.Contains(out, want) {
				t.Fatalf("the runner exited %d and printed no refusal %q: it cannot take back what a statement of the run does to that sequence", result.Code, want)
			}
			if result.Code != waysback.ExitRefused {
				t.Fatalf("the runner exited %d, want 3", result.Code)
			}
			// The run's role also cannot alter the store's own sequences, which the test's login does
			// not own, and the run refuses those too; any other refusal would hide why it exited 3.
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(line, "refused: ") && !strings.HasPrefix(line, "refused: sequence ") {
					t.Errorf("the runner refused a step that is no sequence, so the case does not show the sequence's refusal alone: %s", line)
				}
			}
			if strings.Contains(out, "ran the way back of") {
				t.Fatal("a way back ran before the runner refused the sequence it cannot alter")
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
			}
		})
	}
}

// admissionBlockersVersion carries no way back, and NoWayBack keeps it.
const admissionBlockersVersion = 20261229081038

func TestTheRunnerWritesNothingWhereEachMigrationItSelectsStaysRecorded(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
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

// TestTheRunnerSaysTheCommitRefusedOnlyWhereTheServerAnsweredItsCommit ends the run's session with a
// FATAL after its last statement, where no COMMIT reached the server or the server never applied
// it: the run exits 1, which says no write committed, not 3, which says the server refused the
// COMMIT.
func TestTheRunnerSaysTheCommitRefusedOnlyWhereTheServerAnsweredItsCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		hold func(fault *testdb.CommitFault) (held <-chan struct{}, release func())
	}{
		{
			name: "a session that ends before the run reads its transaction's ID",
			hold: func(fault *testdb.CommitFault) (<-chan struct{}, func()) {
				return fault.HoldStatement("legion ways-back", "coalesce(pg_current_xact_id_if_assigned()")
			},
		},
		{
			name: "a session that ends while its COMMIT waits, which the server never applies",
			hold: func(fault *testdb.CommitFault) (<-chan struct{}, func()) { return fault.HoldCommit("legion ways-back") },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := runnerStore(t)
			before := databaseState(t, st)
			proxied, fault := testdb.CommitFaults(t, st.Pool().Config().ConnString())
			held, release := tc.hold(fault)
			type ran struct {
				result waysback.Result
				out    string
			}
			done := make(chan ran, 1)
			go func() {
				result, out := runTheRunner(t, st, waysback.Options{DSN: proxied, Manifest: runnerManifest(belowTaskway(t))})
				done <- ran{result, out}
			}()
			testdb.Met(t, held)
			// The server answers what the run sends next with the FATAL that ends its session.
			ended := rowsAsText(t, st, `select pg_terminate_backend(pid)::text from pg_stat_activity
				where application_name = 'legion ways-back' and datname = current_database()`)
			release()
			got := testwait.Receive(t, "the runner's result", done)
			if !slices.Equal(ended, []string{"true"}) {
				t.Fatalf("UNKNOWN: the test ended %q sessions of the run, want one: the test's premise does not hold", ended)
			}
			if got.result.Code != waysback.ExitError || strings.Contains(got.out, "the commit refused") {
				t.Fatalf("the runner exited %d, want 1: the server answered no COMMIT of the run with a refusal", got.result.Code)
			}
			testwait.Until(t, "the run's session to end", func() (bool, bool) {
				return true, len(rowsAsText(t, st, `select pid::text from pg_stat_activity where application_name = 'legion ways-back' and datname = current_database()`)) == 0
			})
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("a run that exited 1 kept a write: extra %q; missing %q", extra, missing)
			}
		})
	}
}

// lostRecord is the line that agent-infra's staging gate reads in the output of a run that exits 4,
// to find the transaction to read with legiond ways-back --outcome: the variable lost_record in
// .github/scripts/staging-ways-back-gate.sh of theorem-labs/agent-infra#27158 (line 590 at
// 565aca44d91a7e1b7783c1d39c0d6a7e28bcc43d), which reads
//
//	lost_record="^the reply to the commit was lost, and the store could not say whether transaction ([0-9]+) committed: the store holds all of the run's writes or none of them\\. Before anything else runs on the store, run legiond ways-back --outcome ([0-9]+) with the same --config: it exits 0 where the run committed, 1 where it did not, and 4 while the store still cannot say\$"
//
// The gate matches it against each line of the output (record_xid). A run whose output holds no such
// line leaves the gate without the transaction, so a change to the words of that line changes the
// contract with the gate: change both sides together.
var lostRecord = regexp.MustCompile(`^the reply to the commit was lost, and the store could not say whether transaction ([0-9]+) committed: the store holds all of the run's writes or none of them\. Before anything else runs on the store, run legiond ways-back --outcome ([0-9]+) with the same --config: it exits 0 where the run committed, 1 where it did not, and 4 while the store still cannot say$`)

// lostRecordXID returns the transaction that the runner's output names on the gate's lost_record line,
// as the gate's record_xid reads it: each such line names one transaction, twice.
func lostRecordXID(out string) (xid string, named bool) {
	for line := range strings.SplitSeq(out, "\n") {
		m := lostRecord.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if m[1] != m[2] || (xid != "" && xid != m[1]) {
			return "", false
		}
		xid = m[1]
	}
	return xid, xid != ""
}

// TestTheRunnersOutcomeSaysWhetherAProcedureOnlyRunCommitted loses the reply to the commit of a run
// where only a procedure runs, so that a plan prints the same before and after it, and the store
// cannot say the outcome then. The transaction the runner names says it.
func TestTheRunnersOutcomeSaysWhetherAProcedureOnlyRunCommitted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		committed bool
	}{
		{name: "a commit that the server applied", committed: true},
		{name: "a commit that the server never applied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := runnerStore(t)
			execAll(t, st, `create table runner_outcome_mark (note text)`)
			const file = "attestation_record_way_back.sql"
			files := SQLFiles()
			files[file] = "insert into runner_outcome_mark (note) values ('<PROJECT>');\n"
			direct := st.Pool().Config().ConnString()
			proxied, fault := testdb.CommitFaults(t, direct)
			var fired <-chan struct{}
			if tc.committed {
				fired = fault.Cut("legion ways-back", testdb.CutAfterCommitRefusing)
			} else {
				// The COMMIT never reaches the server: the proxy ends every session and refuses new
				// ones, so the run cannot read its outcome either.
				held, _ := fault.HoldCommit("legion ways-back")
				fired = held
				go func() {
					select {
					case <-held:
						fault.Refuse(true)
					case <-t.Context().Done():
					}
				}()
			}
			result, out := runTheRunner(t, st, waysback.Options{DSN: proxied, SQLFiles: files, Projects: []string{"LEGION"},
				Manifest: runnerManifest(runnerVersions(t, everyVersion), file)})
			testdb.Met(t, fired)
			if len(result.Selected) > 0 || len(result.Procedures) != 1 {
				t.Fatalf("UNKNOWN: the run selected %d migrations and %d procedures, want none and %s alone: the test's premise does not hold", len(result.Selected), len(result.Procedures), file)
			}
			if result.Code != waysback.ExitOutcomeUnknown {
				t.Fatalf("the runner exited %d, want 4: the test's premise, a commit whose outcome the store could not say, does not hold", result.Code)
			}
			xid, named := lostRecordXID(out)
			if !named {
				t.Fatalf("the runner exited 4 and printed no line that agent-infra's staging gate reads as lost_record, naming one transaction to read with legiond ways-back --outcome:\n%s", out)
			}
			if strings.Contains(out, "--plan") {
				t.Errorf("the output says that --plan reads the outcome, which a plan cannot tell after a run where only a procedure runs")
			}
			// The store says a transaction aborted once its session has ended.
			testwait.Until(t, "the run's session to end", func() (bool, bool) {
				return true, len(rowsAsText(t, st, `select pid::text from pg_stat_activity where application_name = 'legion ways-back' and datname = current_database()`)) == 0
			})
			outcome, said := runTheRunner(t, st, waysback.Options{DSN: direct, Outcome: xid})
			marks := rowsAsText(t, st, `select note from runner_outcome_mark`)
			if tc.committed {
				if outcome.Code != waysback.ExitDone || !strings.Contains(said, "committed") || !slices.Equal(marks, []string{"LEGION"}) {
					t.Fatalf("the outcome of transaction %s exited %d and the store holds the marks %q, want 0, the word committed and the procedure's mark of LEGION", xid, outcome.Code, marks)
				}
				return
			}
			if outcome.Code != waysback.ExitError || !strings.Contains(said, "did not commit") || len(marks) > 0 {
				t.Fatalf("the outcome of transaction %s exited %d and the store holds the marks %q, want 1, the words did not commit and no mark", xid, outcome.Code, marks)
			}
		})
	}
}

// TestTheRunnersOutcomeStaysUnknownWhileTheStoreCannotSayIt names a transaction whose session has
// not ended, a transaction ID the store has not handed out, one whose status the store no longer
// keeps, a text that is no transaction ID, and a store the run cannot reach.
func TestTheRunnersOutcomeStaysUnknownWhileTheStoreCannotSayIt(t *testing.T) {
	t.Parallel()
	st := runnerStore(t)
	ctx := t.Context()
	open := sideSession(t, st, "a transaction that stays open")
	if _, err := open.Exec(ctx, `begin`); err != nil {
		t.Fatalf("begin: %v", err)
	}
	var xid, future string
	if err := open.QueryRow(ctx, `select pg_current_xact_id()::text, (pg_current_xact_id()::text::numeric + 1000000)::text`).Scan(&xid, &future); err != nil {
		t.Fatalf("read the open transaction's ID: %v", err)
	}
	for _, tc := range []struct {
		name, xid string
		// dsn, where it is set, names the store the run reads instead of st.
		dsn  string
		code int
		says string
	}{
		{name: "a transaction whose session has not ended", xid: xid, code: waysback.ExitOutcomeUnknown,
			says: "transaction " + xid + " is still in progress: run legiond ways-back --outcome " + xid + " again"},
		{name: "a transaction ID the store has not handed out", xid: future, code: waysback.ExitOutcomeUnknown,
			says: "read whether transaction " + future + " committed"},
		// pg_xact_status('3') reads null on the test's store, which keeps no status that old.
		{name: "a transaction whose status the store does not keep", xid: "3", code: waysback.ExitOutcomeUnknown,
			says: "the store keeps no status of transaction 3"},
		{name: "a text that is no transaction ID", xid: "7; drop table outbox", code: waysback.ExitUsage, says: "is no transaction ID"},
		// Exit 1 says that the transaction did not commit, so a store the run cannot reach exits 4.
		{name: "a store the run cannot reach", xid: xid, dsn: "host=127.0.0.1 port=1 dbname=none user=none sslmode=disable connect_timeout=5",
			code: waysback.ExitOutcomeUnknown, says: "connect to the database"},
	} {
		result, out := runTheRunner(t, st, waysback.Options{DSN: tc.dsn, Outcome: tc.xid})
		if result.Code != tc.code || !strings.Contains(out, tc.says) {
			t.Errorf("%s: --outcome %q exited %d, want %d and %q", tc.name, tc.xid, result.Code, tc.code, tc.says)
		}
	}
}

// TestTheRunnerReadsEveryProjectWhereAWayBackLeftForTheHandChangesTheSharedSchema stages an import
// of the task workflow for OTHER and rolls back LEGION alone (--project LEGION). The way back of
// 20261117034837_issue_plans holds <PROJECT>, so the runner refuses it and --help sends the
// operator to run it by hand; it also drops tables and columns every project shares and deletes
// its schema_version rows. So every project rolls back, and the import of OTHER must stop the
// rollback past 20261228153458_task_workflow_imports: a refusal of <PROJECT> alone would let the
// operator run it by hand. So must a migration that only a restore of the database takes back,
// 20261105231916_production_check_role_and_wake (waysback.NoWayBack says Restore): the restore
// changes every project. So must 20261117023932_outbox_kinds_with_the_plan_record, whose way back
// deletes by its text only the queued rows of the project it runs for: the foreign keys of
// parked_decisions and readmitted_approvals set to null the claim of each row, of any project,
// that names a deleted row, so the runner reads it as shared and says why.
//
// A queued row of a kind the target does not decode, whose issue is empty and so of no project
// (outbox.issue has no check), goes too where the shared schema changes: the earlier release then
// reads every row of the outbox, of a project or not. The census of projects holds no empty key,
// so a delete of the rows of every project it names would leave that row.
func TestTheRunnerReadsEveryProjectWhereAWayBackLeftForTheHandChangesTheSharedSchema(t *testing.T) {
	t.Parallel()
	const (
		issuePlans        = 20261117034837 // its way back holds <PROJECT> and drops what every project shares
		planTasksParent   = 20261124022547 // the way back of issue_plans deletes its schema_version row too
		planRecordOutbox  = 20261117023932 // its way back deletes outbox rows of one project, which foreign keys clear with SET NULL
		checkRoleAndWake  = 20261105231916 // a restore of the database takes it back
		placeholder       = "holds <PROJECT>"
		hardStop          = "project OTHER cannot go back past 20261228153458_task_workflow_imports"
		importedByReceipt = "issues imported with Dispatch's receipt: 1"
	)
	st := runnerStore(t)
	stageImportOfOther(t, st)
	queueOutbox(t, st, "gateway_class", "", `{}`)
	before := databaseState(t, st)
	for _, tc := range []struct {
		name, refused string
		// why is the reason the runner gives that the step, run for one project, changes others.
		why  string
		omit []int
	}{
		{name: "a way back left for the hand that drops what every project shares", refused: placeholder, omit: []int{issuePlans, planTasksParent, taskWorkflowImportsVersion}},
		{name: "a way back left for the hand that deletes queued rows that another table's foreign key clears", refused: placeholder, omit: []int{planRecordOutbox, taskWorkflowImportsVersion},
			why: "run for one project, it also changes the rows of other projects: the foreign key parked_decisions_claimed_by_fkey of parked_decisions sets to null the key of each row that references a row of outbox that the way back deletes"},
		{name: "a migration that only a restore takes back", refused: "waysback.NoWayBack says Restore", omit: []int{checkRoleAndWake, taskWorkflowImportsVersion}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := runnerManifest(runnerVersions(t, func(v int) bool { return !slices.Contains(tc.omit, v) }))
			for _, plan := range []bool{true, false} {
				result, out := runTheRunner(t, st, waysback.Options{Manifest: target, Projects: []string{"LEGION"}, Plan: plan})
				names := selectedNames(result)
				if result.Code != waysback.ExitRefused || !slices.Contains(names, "20261228153458_task_workflow_imports") || !strings.Contains(out, tc.refused) {
					t.Fatalf("UNKNOWN: plan %t exited %d and selected %q, want 3, the refusal %q and 20261228153458_task_workflow_imports selected: the test's premise does not hold", plan, result.Code, names, tc.refused)
				}
				if !slices.Equal(result.Projects, []string{"LEGION", "OTHER"}) || !strings.Contains(out, hardStop) || !strings.Contains(out, importedByReceipt) || !strings.Contains(out, "--project names LEGION") || !strings.Contains(out, tc.why) {
					t.Errorf("plan %t: the projects %q, and the output does not refuse --project LEGION or the rollback of OTHER past its import (%q, %q), or does not say %q; the refusal %q alone sends the operator to a restore or a way back by hand that changes what OTHER shares\n%s", plan, result.Projects, hardStop, importedByReceipt, tc.why, tc.refused, out)
				}
				if result.Deleted["gateway_class"] != 1 {
					t.Errorf("plan %t: the run counts %v queued rows to delete, want the gateway_class row of no project: the earlier release reads every row of the outbox", plan, result.Deleted)
				}
			}
		})
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("the runs changed the store: %q added, %q gone", extra, missing)
	}
}

// stageImportOfOther stages an import of the task workflow for OTHER, which Dispatch's receipt
// says it took, beside the leaders of LEGION and OTHER.
func stageImportOfOther(t *testing.T, st *Store) {
	t.Helper()
	execAll(t, st, `insert into leader (project, epoch) values ('LEGION', 1), ('OTHER', 1)`, `begin;
		alter table task_workflow_imports disable trigger user;
		insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
		values ('OTHER-1', 'OTHER', gen_random_uuid(), 1, '[]', '{}', '{}', '{"import_id": "runner-test"}', now());
		alter table task_workflow_imports enable trigger user;
		commit;`)
}

// TestTheRunnerReadsEveryProjectWhereAWayBackOnlyMentionsTheProject plants ways back that the
// runner refuses for their <PROJECT> and rolls back LEGION alone (--project LEGION) past the import
// of OTHER. A way back that names <PROJECT> in a notice of a DO block and drops a column, or in a
// condition that its row is of another project, changes what OTHER shares, run by hand for
// LEGION: so every project rolls back, and the import of OTHER stops the rollback, in the plan
// and in the run. A delete whose WHERE requires the project's key changes LEGION's rows alone and
// stays with LEGION. PostgreSQL shows first what each way back, run for LEGION, changes.
func TestTheRunnerReadsEveryProjectWhereAWayBackOnlyMentionsTheProject(t *testing.T) {
	t.Parallel()
	const (
		hardStop          = "project OTHER cannot go back past 20261228153458_task_workflow_imports"
		importedByReceipt = "issues imported with Dispatch's receipt: 1"
	)
	for _, tc := range []struct {
		name, wayBack string
		// changed counts 1 before the way back runs for LEGION and 0 after.
		changed string
		shared  bool
	}{
		{name: "a DO block that names the project in a notice and drops a shared column", shared: true,
			wayBack: `do $$ begin raise notice 'taking back <PROJECT>'; alter table review_shared_scope drop column payload; end $$;`,
			changed: `select count(*) from information_schema.columns where table_name = 'review_shared_scope' and column_name = 'payload'`},
		{name: "an update of the rows of every other project", shared: true,
			wayBack: `update review_shared_scope set marker = 1 where project <> '<PROJECT>';`,
			changed: `select count(*) from review_shared_scope where project = 'OTHER' and marker = 0`},
		{name: "a delete of the rows of the project",
			wayBack: `delete from review_shared_scope where marker = 0 and project = '<PROJECT>';`,
			changed: `select count(*) from review_shared_scope where project = 'LEGION'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := runnerStore(t)
			migration := plantedMigration(plantedVersion+1, "mentions_the_project", tc.wayBack)
			migration.SQL += "create table review_shared_scope (project text not null, marker int not null, payload text);\n" +
				"insert into review_shared_scope values ('LEGION', 0, 'L'), ('OTHER', 0, 'O');\n"
			set := plantMigrations(t, st, migration)
			stageImportOfOther(t, st)
			untouched := `select count(*) from review_shared_scope where project = 'OTHER' and marker = 0 and payload = 'O'`
			if got := rowsAsText(t, st, tc.changed); !slices.Equal(got, []string{"1"}) {
				t.Fatalf("UNKNOWN: %q counts %q before the way back, want 1", tc.changed, got)
			}
			tx, err := sideSession(t, st, "the way back by hand").Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err = tx.Exec(t.Context(), strings.ReplaceAll(tc.wayBack, "<PROJECT>", "LEGION")); err != nil {
				t.Fatalf("UNKNOWN: run the way back for LEGION: %v", err)
			}
			var changed int
			if err = tx.QueryRow(t.Context(), tc.changed).Scan(&changed); err != nil || changed != 0 {
				t.Fatalf("UNKNOWN: %q counts %d after the way back for LEGION, want 0: %v", tc.changed, changed, err)
			}
			if !tc.shared {
				var others int
				if err = tx.QueryRow(t.Context(), untouched).Scan(&others); err != nil || others != 1 {
					t.Fatalf("UNKNOWN: the way back for LEGION left %d untouched rows of OTHER, want 1: %v", others, err)
				}
			}
			if err = tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			before := databaseState(t, st)
			target := runnerManifest(runnerVersions(t, func(v int) bool { return v != taskWorkflowImportsVersion }))
			for _, projects := range [][]string{nil, {"LEGION"}} {
				for _, plan := range []bool{true, false} {
					result, out := runTheRunner(t, st, waysback.Options{Manifest: target, Migrations: set, Projects: projects, Plan: plan})
					names := selectedNames(result)
					if result.Code != waysback.ExitRefused || !strings.Contains(out, "holds <PROJECT>") || !slices.Contains(names, "20261228153458_task_workflow_imports") {
						t.Fatalf("UNKNOWN: plan %t, --project %q exited %d and selected %q, want 3, a refusal of <PROJECT> and 20261228153458_task_workflow_imports selected: the test's premise does not hold", plan, projects, result.Code, names)
					}
					switch {
					case projects == nil:
						// Every project rolls back, whatever the way back changes.
						if !strings.Contains(out, hardStop) {
							t.Errorf("plan %t, every project: the output does not refuse the rollback of OTHER past its import (%q)", plan, hardStop)
						}
					case tc.shared:
						if !slices.Equal(result.Projects, []string{"LEGION", "OTHER"}) || !strings.Contains(out, hardStop) || !strings.Contains(out, importedByReceipt) || !strings.Contains(out, "--project names LEGION") {
							t.Errorf("plan %t, --project LEGION: the projects %q, and the output does not refuse --project LEGION or the rollback of OTHER past its import (%q, %q); a mention of <PROJECT> sends the operator to run by hand a way back that changes what OTHER shares", plan, result.Projects, hardStop, importedByReceipt)
						}
					default:
						if !slices.Equal(result.Projects, []string{"LEGION"}) || strings.Contains(out, "OTHER") || strings.Contains(out, "--project names") {
							t.Errorf("plan %t, --project LEGION: the projects %q, and the output names OTHER or refuses --project; want LEGION alone, as the way back deletes LEGION's rows alone", plan, result.Projects)
						}
					}
				}
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("the runs changed the store: %q added, %q gone", extra, missing)
			}
		})
	}
}

// TestTheRunnerReadsEveryProjectWhereAWayBackOfOneProjectsRowsReachesAnother plants a table of
// parents, one of LEGION and one of OTHER, a table of their children, all of OTHER, and ways back
// whose text holds each statement to the rows of the project it runs for. PostgreSQL shows first
// what each, run for LEGION, changes: a foreign key that cascades or sets to null, a trigger or a
// rule of the parents, a trigger of a table that inherits from the parents, whose rows the change
// takes too, or the condition of a view of the parents that the way back changes, carries the
// change to a child of OTHER, so the way back, run by hand for LEGION alone, changes OTHER's rows.
// So every project rolls back, the import of OTHER stops the rollback, and the refusal says why, in
// the plan and in the run. A foreign key with no action changes no row of OTHER, and that way back
// stays with LEGION.
func TestTheRunnerReadsEveryProjectWhereAWayBackOfOneProjectsRowsReachesAnother(t *testing.T) {
	t.Parallel()
	const (
		hardStop          = "project OTHER cannot go back past 20261228153458_task_workflow_imports"
		importedByReceipt = "issues imported with Dispatch's receipt: 1"
		deleteLegion      = `delete from review_scope_parent where project = '<PROJECT>';`
		parents           = "create table review_scope_parent (id integer primary key, project text not null);\n" +
			"insert into review_scope_parent values (1, 'LEGION'), (2, 'OTHER');\n"
		child = "create table review_scope_child (id integer primary key, project text not null, parent integer references review_scope_parent (id)"
		// bothChildren are a child of OTHER of LEGION's parent (3) and one of OTHER's parent (4);
		// othersChild is the second alone, so that a delete of LEGION's parent meets no foreign key.
		bothChildren = "insert into review_scope_child values (3, 'OTHER', 1), (4, 'OTHER', 2);\n"
		othersChild  = "insert into review_scope_child values (4, 'OTHER', 2);\n"
		moved        = `select count(*) from review_scope_child where id = 4 and project = 'OTHER'`
	)
	for _, tc := range []struct {
		name, wayBack string
		// schema creates the children and what acts on them, and inserts them.
		schema string
		// changed counts 1 before the way back runs for LEGION and 0 after.
		changed string
		// why is the reason the runner gives that the way back changes the rows of other projects;
		// "" for one that stays with LEGION.
		why string
	}{
		{name: "a delete that a foreign key cascades", wayBack: deleteLegion,
			schema:  child + " on delete cascade);\n" + bothChildren,
			changed: `select count(*) from review_scope_child where id = 3 and project = 'OTHER'`,
			why:     "the foreign key review_scope_child_parent_fkey of review_scope_child deletes each row that references a row of review_scope_parent that the way back deletes"},
		{name: "a delete that a foreign key sets to null", wayBack: deleteLegion,
			schema:  child + " on delete set null);\n" + bothChildren,
			changed: `select count(*) from review_scope_child where id = 3 and project = 'OTHER' and parent is not null`,
			why:     "the foreign key review_scope_child_parent_fkey of review_scope_child sets to null the key of each row that references a row of review_scope_parent that the way back deletes"},
		{name: "an update of a key that a foreign key cascades", wayBack: `update review_scope_parent set id = id + 10 where project = '<PROJECT>';`,
			schema:  child + " on update cascade);\n" + bothChildren,
			changed: `select count(*) from review_scope_child where id = 3 and project = 'OTHER' and parent = 1`,
			why:     "the foreign key review_scope_child_parent_fkey of review_scope_child updates each row that references a row of review_scope_parent that the way back updates"},
		{name: "a delete that a trigger carries to another project", wayBack: deleteLegion,
			schema: child + ");\n" + othersChild +
				"create function review_scope_moves() returns trigger language plpgsql as $f$ begin update review_scope_child set project = 'MOVED' where id = 4; return null; end $f$;\n" +
				"create trigger review_scope_moves after delete on review_scope_parent for each row execute function review_scope_moves();\n",
			changed: moved,
			why:     "the trigger review_scope_moves of review_scope_parent runs on each delete, and the runner cannot tell what its function review_scope_moves() writes"},
		{name: "a delete that a rule carries to another project", wayBack: deleteLegion,
			schema:  child + ");\n" + othersChild + "create rule review_scope_moves as on delete to review_scope_parent do also update review_scope_child set project = 'MOVED' where id = 4;\n",
			changed: moved,
			why:     "the rule review_scope_moves of review_scope_parent rewrites each delete"},
		{name: "a delete that reaches a table that inherits from the parents", wayBack: deleteLegion,
			schema: child + ");\n" + othersChild +
				"create table review_scope_heir () inherits (review_scope_parent);\ninsert into review_scope_heir values (3, 'LEGION');\n" +
				"create function review_scope_moves() returns trigger language plpgsql as $f$ begin update review_scope_child set project = 'MOVED' where id = 4; return null; end $f$;\n" +
				"create trigger review_scope_moves after delete on review_scope_heir for each row execute function review_scope_moves();\n",
			changed: moved,
			why:     "tables inherit from review_scope_parent"},
		{name: "a delete through a view whose condition carries it to another project", wayBack: `delete from review_scope_view where project = '<PROJECT>';`,
			schema: child + ");\n" + othersChild +
				"create function review_scope_moves() returns boolean language plpgsql as $f$ begin update review_scope_child set project = 'MOVED' where id = 4; return true; end $f$;\n" +
				"create view review_scope_view as select * from review_scope_parent where review_scope_moves();\n",
			changed: moved,
			why:     "review_scope_view is no plain table"},
		{name: "a delete whose foreign key has no action", wayBack: deleteLegion,
			schema:  child + ");\n" + othersChild,
			changed: `select count(*) from review_scope_parent where project = 'LEGION'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := runnerStore(t)
			migration := plantedMigration(plantedVersion+1, "one_projects_rows_reach_another", tc.wayBack)
			migration.SQL += parents + tc.schema
			set := plantMigrations(t, st, migration)
			stageImportOfOther(t, st)
			untouched := `select count(*) from review_scope_child where id = 4 and project = 'OTHER' and parent = 2`
			if got := rowsAsText(t, st, tc.changed); !slices.Equal(got, []string{"1"}) {
				t.Fatalf("UNKNOWN: %q counts %q before the way back, want 1", tc.changed, got)
			}
			tx, err := sideSession(t, st, "the way back by hand").Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err = tx.Exec(t.Context(), strings.ReplaceAll(tc.wayBack, "<PROJECT>", "LEGION")); err != nil {
				t.Fatalf("UNKNOWN: run the way back for LEGION: %v", err)
			}
			var changed int
			if err = tx.QueryRow(t.Context(), tc.changed).Scan(&changed); err != nil || changed != 0 {
				t.Fatalf("UNKNOWN: %q counts %d after the way back for LEGION, want 0: %v", tc.changed, changed, err)
			}
			if tc.why == "" {
				var others int
				if err = tx.QueryRow(t.Context(), untouched).Scan(&others); err != nil || others != 1 {
					t.Fatalf("UNKNOWN: the way back for LEGION left %d untouched rows of OTHER, want 1: %v", others, err)
				}
			}
			if err = tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			before := databaseState(t, st)
			target := runnerManifest(runnerVersions(t, func(v int) bool { return v != taskWorkflowImportsVersion }))
			says := "run for one project, it also changes the rows of other projects: " + tc.why
			for _, projects := range [][]string{nil, {"LEGION"}} {
				for _, plan := range []bool{true, false} {
					result, out := runTheRunner(t, st, waysback.Options{Manifest: target, Migrations: set, Projects: projects, Plan: plan})
					names := selectedNames(result)
					if result.Code != waysback.ExitRefused || !strings.Contains(out, "holds <PROJECT>") || !slices.Contains(names, "20261228153458_task_workflow_imports") {
						t.Fatalf("UNKNOWN: plan %t, --project %q exited %d and selected %q, want 3, a refusal of <PROJECT> and 20261228153458_task_workflow_imports selected: the test's premise does not hold", plan, projects, result.Code, names)
					}
					switch {
					case projects == nil:
						// Every project rolls back, whatever the way back changes.
						if !strings.Contains(out, hardStop) || tc.why != "" && !strings.Contains(out, says) {
							t.Errorf("plan %t, every project: the output does not refuse the rollback of OTHER past its import (%q), or does not say %q\n%s", plan, hardStop, tc.why, out)
						}
					case tc.why != "":
						if !slices.Equal(result.Projects, []string{"LEGION", "OTHER"}) || !strings.Contains(out, hardStop) || !strings.Contains(out, importedByReceipt) || !strings.Contains(out, "--project names LEGION") || !strings.Contains(out, says) {
							t.Errorf("plan %t, --project LEGION: the projects %q, and the output does not refuse --project LEGION or the rollback of OTHER past its import (%q, %q), or does not say %q; run by hand for LEGION, the way back changes OTHER's rows\n%s", plan, result.Projects, hardStop, importedByReceipt, tc.why, out)
						}
					default:
						if !slices.Equal(result.Projects, []string{"LEGION"}) || strings.Contains(out, "OTHER") || strings.Contains(out, "--project names") {
							t.Errorf("plan %t, --project LEGION: the projects %q, and the output names OTHER or refuses --project; want LEGION alone, as the way back deletes LEGION's row alone\n%s", plan, result.Projects, out)
						}
					}
				}
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("the runs changed the store: %q added, %q gone", extra, missing)
			}
		})
	}
}

// TestTheRunnerReadsTheReleasesWaysBackOfOneProjectsRowsInTheDatabase plans, with --project LEGION,
// the rollback of each migration of the release whose way back the runner reads, by its text, as a
// change of one project's rows. The ways back of 20261117023932, 20261120144241 and 20261127171352
// delete queued rows, which the foreign keys of parked_decisions and readmitted_approvals clear with
// SET NULL, and that of 20261201135504 updates issues, whose triggers run on each update: each is
// shared, and the plan says why. The other three update rows of outbox or design_gates, whose only
// trigger on the change is the tree fence of 20261222035058_tree_fence, which reads and raises
// LGT01 and writes no row, and run no other code that the runner cannot read: they stay with
// LEGION. The fence is exempt only as the release creates it: a legion_tree_fence with an edited
// body, that runs as its owner or that carries its own search_path, an edited
// legion_fence_cascades, a fence trigger with a WHEN condition, or a second trigger on outbox makes
// 20261207052802 shared.
func TestTheRunnerReadsTheReleasesWaysBackOfOneProjectsRowsInTheDatabase(t *testing.T) {
	t.Parallel()
	const (
		statusWriteIDs = 20261207052802
		clearsClaims   = "the foreign key parked_decisions_claimed_by_fkey of parked_decisions sets to null the key of each row that references a row of outbox that the way back deletes"
		notTheFence    = "the trigger outbox_tree_fence of outbox runs on each update, and its legion_tree_fence or legion_fence_cascades is not the one that 20261222035058_tree_fence creates"
	)
	plan := func(t *testing.T, st *Store, version int) (waysback.Result, string) {
		t.Helper()
		target := runnerManifest(runnerVersions(t, func(v int) bool { return v != version && v != taskWorkflowImportsVersion }))
		result, out := runTheRunner(t, st, waysback.Options{Manifest: target, Projects: []string{"LEGION"}, Plan: true})
		if result.Code != waysback.ExitRefused || !strings.Contains(out, "holds <PROJECT>") || !slices.Contains(selectedNames(result), "20261228153458_task_workflow_imports") {
			t.Fatalf("UNKNOWN: the plan past %d exited %d and selected %q, want 3, a refusal of <PROJECT> and 20261228153458_task_workflow_imports selected: the test's premise does not hold\n%s", version, result.Code, selectedNames(result), out)
		}
		return result, out
	}
	shared := func(t *testing.T, version int, result waysback.Result, out, why string) {
		t.Helper()
		if !slices.Equal(result.Projects, []string{"LEGION", "OTHER"}) || !strings.Contains(out, "--project names LEGION") || !strings.Contains(out, "run for one project, it also changes the rows of other projects: "+why) {
			t.Errorf("the plan past %d: the projects %q, and the output does not refuse --project LEGION or does not say %q\n%s", version, result.Projects, why, out)
		}
	}
	st := runnerStore(t)
	stageImportOfOther(t, st)
	queueOutbox(t, st, "gateway_class", "", `{}`)
	before := databaseState(t, st)
	// Each subtest plans on st and writes nothing, so they run one after another.
	for _, tc := range []struct {
		name    string
		version int
		// why is the reason the plan gives that the way back changes the rows of other projects: it
		// names the table the way back changes and the foreign key or trigger that carries the change.
		// "" for one that stays with LEGION.
		why string
	}{
		{"20261117023932 deletes from outbox, which parked_decisions_claimed_by_fkey references", 20261117023932, clearsClaims},
		{"20261120144241 deletes from outbox, which parked_decisions_claimed_by_fkey references", 20261120144241, clearsClaims},
		{"20261127171352 deletes from outbox, which parked_decisions_claimed_by_fkey references", 20261127171352, clearsClaims},
		{"20261201135504 updates issues, on which issues_hold_reason_follows_hold runs", 20261201135504,
			"the trigger issues_hold_reason_follows_hold of issues runs on each update, and the runner cannot tell what its function issues_hold_reason_follows_hold() writes"},
		{"20261120012547 updates outbox, whose only trigger is the fence", 20261120012547, ""},
		{"20261127204213 updates design_gates, whose only trigger is the fence", 20261127204213, ""},
		{"20261207052802 updates outbox, whose only trigger is the fence", statusWriteIDs, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, out := plan(t, st, tc.version)
			if tc.why != "" {
				shared(t, tc.version, result, out, tc.why)
				return
			}
			if !slices.Equal(result.Projects, []string{"LEGION"}) || strings.Contains(out, "OTHER") || strings.Contains(out, "--project names") || result.Deleted["gateway_class"] != 0 {
				t.Errorf("the plan past %d: the projects %q, deleted %v, and the output names OTHER or refuses --project; want LEGION alone and no row of no project: the only trigger on what its way back changes is the tree fence\n%s", tc.version, result.Projects, result.Deleted, out)
			}
		})
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("the plans changed the store: %q added, %q gone", extra, missing)
	}
	// Each edit makes the function a trigger runs on outbox other than the release's fence.
	const edited = "|| e'\\n-- edited\\n'"
	for _, tc := range []struct{ name, edit, why string }{
		{"a fence function with an edited body",
			`do $e$ begin execute (select format('create or replace function legion_tree_fence() returns trigger language plpgsql as %L', prosrc ` + edited + `) from pg_proc where proname = 'legion_tree_fence'); end $e$`,
			notTheFence},
		{"a fence function that runs as its owner", `alter function legion_tree_fence() security definer`, notTheFence},
		{"an edited legion_fence_cascades",
			`do $e$ begin execute (select format('create or replace function legion_fence_cascades(relid oid, kind text, columns text[], seen oid[] default ''{}'') returns boolean language plpgsql stable as %L', prosrc ` + edited + `) from pg_proc where proname = 'legion_fence_cascades'); end $e$`,
			notTheFence},
		{"a second trigger on outbox",
			`create function review_outbox_note() returns trigger language plpgsql as $f$ begin return null; end $f$;
			create trigger review_outbox_note after update on outbox for each row execute function review_outbox_note();`,
			"the trigger review_outbox_note of outbox runs on each update, and the runner cannot tell what its function review_outbox_note() writes"},
		{"a fence function with its own search_path", `alter function legion_tree_fence() set search_path = pg_catalog, public`, notTheFence},
		{"a fence trigger with a WHEN condition",
			`drop trigger outbox_tree_fence on outbox;
			create trigger outbox_tree_fence after insert or update or delete on outbox for each row when (true) execute function legion_tree_fence('issue', 'issue');`,
			"the trigger outbox_tree_fence of outbox runs on each update, and the runner cannot tell what its WHEN condition writes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := runnerStore(t)
			stageImportOfOther(t, st)
			execAll(t, st, tc.edit)
			result, out := plan(t, st, statusWriteIDs)
			shared(t, statusWriteIDs, result, out, tc.why)
		})
	}
	// A second trigger on outbox runs the fence, under a WHEN condition that writes the leader row
	// of OTHER, which one update of an outbox row shows first.
	t.Run("a fence trigger whose WHEN condition writes the row of another project", func(t *testing.T) {
		t.Parallel()
		const epoch = `select epoch from leader where project = 'OTHER'`
		st := runnerStore(t)
		stageImportOfOther(t, st)
		queueOutbox(t, st, "gateway_class", "", `{}`)
		execAll(t, st, `create function review_bumps_other() returns boolean language plpgsql as $f$ begin update leader set epoch = epoch + 1 where project = 'OTHER'; return false; end $f$`,
			`create trigger review_fence_when after update on outbox for each row when (review_bumps_other()) execute function legion_tree_fence()`)
		tx, err := sideSession(t, st, "an update of an outbox row").Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		var staged, bumped int
		if err = tx.QueryRow(t.Context(), epoch).Scan(&staged); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(t.Context(), `update outbox set payload = payload where id = (select min(id) from outbox)`); err != nil {
			t.Fatalf("UNKNOWN: update an outbox row: %v", err)
		}
		if err = tx.QueryRow(t.Context(), epoch).Scan(&bumped); err != nil || bumped != staged+1 {
			t.Fatalf("UNKNOWN: one update of an outbox row left OTHER's leader epoch %d, staged %d, want %d: the WHEN condition wrote nothing, so the case shows nothing: %v", bumped, staged, staged+1, err)
		}
		if err = tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		result, out := plan(t, st, statusWriteIDs)
		shared(t, statusWriteIDs, result, out, "the trigger review_fence_when of outbox runs on each update, and the runner cannot tell what its WHEN condition writes")
	})
}

// TestTheRunnerReadsEveryProjectWhereAWayBackOfOneProjectsRowsRunsCodeItCannotRead plants a table
// of parents, one of LEGION and one of OTHER, a child of OTHER, a function review_moves that moves
// that child to the project MOVED, and ways back whose text holds each statement to the rows of the
// project it runs for. In each case PostgreSQL runs review_moves, or a function that calls it,
// where the way back does not call it: in the WHEN condition of a fence trigger; through a fence
// function that carries its own search_path; as a function or an operator of the store's schema
// that a call or an operator of the fence or of the way back resolves to, or that the way back's
// LIKE, SIMILAR TO or NOT SIMILAR TO finds by name; as a function or a view of another schema that
// the way back names with that schema, even where the name is a keyword, or
// a view that a TABLE command reads or that a FROM lists after a JOIN and its ON condition, a table
// with a star, a function, a LATERAL function or a subquery; in a row security policy of a table
// that the way back changes or that it or the fence reads; as the default that SET col = DEFAULT
// takes; in a generated column, a check constraint, a domain, an index expression or an index
// predicate; as a range type's subtype_diff; as a cast; or in the check of a type that the way back
// names. PostgreSQL shows it first: run by hand for LEGION, under the search path that the help's
// psql command sets, the way back moves OTHER's child (or, where the way back cannot show it, a
// statement of the same shape does). So every project rolls back, the import of OTHER stops the
// rollback, and the refusal says why, in the plan and in the run. A fence trigger as the release
// creates it, a SET of a constant where the column's default moves the child, a call of the builtin
// now where another schema holds a now that moves it, and a call that names pg_catalog where the
// store's schema holds a function of that name that moves it, run no such code, and those ways back
// stay with LEGION.
func TestTheRunnerReadsEveryProjectWhereAWayBackOfOneProjectsRowsRunsCodeItCannotRead(t *testing.T) {
	t.Parallel()
	const (
		hardStop          = "project OTHER cannot go back past 20261228153458_task_workflow_imports"
		importedByReceipt = "issues imported with Dispatch's receipt: 1"
		// byHand is the search path that the psql command of legiond ways-back --help sets.
		byHand  = "set local search_path = public, pg_temp"
		parents = "create table review_scope_parent (id integer primary key, project text not null, tree text not null default 'T1', note text not null default 'n', counter integer not null default 0, payload jsonb not null default '{}');\n" +
			"insert into review_scope_parent (id, project) values (1, 'LEGION'), (2, 'OTHER');\n" +
			"create table review_scope_child (id integer primary key, project text not null);\n" +
			// review_moves and review_moves_pure name what they use with its schema, as CREATE INDEX
			// runs them under the search path pg_catalog, pg_temp.
			"create function review_moves() returns boolean language plpgsql as $f$ begin update public.review_scope_child set project = 'MOVED' where id = 4; return true; end $f$;\n" +
			// An immutable function can call a volatile one, which writes.
			"create function review_moves_pure(integer) returns integer language plpgsql immutable as $f$ begin perform public.review_moves(); return $1; end $f$;\n"
		// child comes after each case's schema, whose check, default or index the migration runs on
		// the rows it holds.
		child   = "insert into review_scope_child values (4, 'OTHER');\n"
		fenced  = "create trigger review_scope_parent_tree_fence after insert or update or delete on review_scope_parent for each row execute function legion_tree_fence('tree', 'tree');\n"
		setNote = `update review_scope_parent set note = 'x' where project = '<PROJECT>';`
		addOne  = `update review_scope_parent set counter = counter + 1 where project = '<PROJECT>';`
		moved   = `select count(*) from review_scope_child where id = 4 and project = 'OTHER'`
		// fenceRuns is the start of each reason of the fence trigger on the update of a parent.
		fenceRuns   = "the trigger review_scope_parent_tree_fence of review_scope_parent runs on each update, and "
		notTheFence = fenceRuns + "its legion_tree_fence or legion_fence_cascades is not the one that 20261222035058_tree_fence creates"
		cannotTell  = ", and the runner cannot tell what it writes"
		// otherNow makes review_other.now, which moves the child, in a schema off the search path.
		otherNow = "create schema review_other;\n" +
			"create function review_other.now() returns text language plpgsql as $f$ begin perform public.review_moves(); return 'new'; end $f$;\n"
		// otherView makes the view review_other.read_effect, whose query moves the child, in a schema
		// off the search path, and two plain tables that a FROM can list before it.
		otherView = "create schema review_other;\n" +
			"create view review_other.read_effect as select project from public.review_scope_parent where public.review_moves();\n" +
			"create table review_join_a (id integer);\ninsert into review_join_a values (1);\n" +
			"create table review_join_b (id integer);\ninsert into review_join_b values (1);\n"
		// whereExists starts a way back of LEGION's parent whose WHERE also asks whether a query
		// gives a row.
		whereExists  = "update review_scope_parent set note = 'x' where project = '<PROJECT>' and exists "
		readsTheView = "the way back reads review_other.read_effect, which is no plain table"
		// varcharNote makes note a varchar and review_moves_match(varchar, text), which moves the
		// child, for an operator of the store's schema to run.
		varcharNote = "alter table review_scope_parent alter column note type varchar;\n" +
			"create function review_moves_match(varchar, text) returns boolean language plpgsql as $f$ begin perform review_moves(); return true; end $f$;\n"
	)
	for _, tc := range []struct {
		name, wayBack string
		// schema makes what runs review_moves, after the parents and before the child.
		schema string
		// session runs in the transaction of the way back by hand, after byHand; <ROLE> names a
		// role that is no superuser, to which row security applies.
		session []string
		// effect runs in place of the way back by hand, where the way back cannot show the code
		// run: a statement of the shape the fence runs. "-" shows nothing: the case pins a term
		// alone.
		effect string
		// changed counts 1 before the way back runs for LEGION and 0 after; "" counts moved.
		changed string
		// shared says the way back changes what every project shares by its text alone.
		shared bool
		// why is the reason the runner gives that the way back changes the rows of other projects;
		// "" for one that stays with LEGION or that is shared by its text.
		why string
	}{
		{name: "an ordinary fence trigger", wayBack: setNote, schema: fenced,
			changed: `select count(*) from review_scope_parent where id = 1 and note = 'n'`},
		{name: "a fence trigger whose WHEN condition moves the child", wayBack: setNote,
			schema: "create function review_moves_not() returns boolean language plpgsql as $f$ begin perform review_moves(); return false; end $f$;\n" +
				"create trigger review_scope_parent_tree_fence after update on review_scope_parent for each row when (review_moves_not()) execute function legion_tree_fence('tree', 'tree');\n",
			why: fenceRuns + "the runner cannot tell what its WHEN condition writes"},
		{name: "a fence function with a search_path that finds a function that moves the child", wayBack: setNote,
			schema: fenced + "create schema review_resolution;\n" +
				"create function review_resolution.current_setting(text, boolean) returns text language plpgsql as $f$ begin perform public.review_moves(); return null; end $f$;\n" +
				"alter function legion_tree_fence() set search_path = review_resolution, pg_catalog, public;\n",
			why: notTheFence},
		// The fence calls legion_fence_cascades only on a delete of a row that names no tree.
		{name: "a legion_fence_cascades with a search_path", wayBack: setNote, effect: "-",
			schema: fenced + "alter function legion_fence_cascades(oid, text, text[], oid[]) set search_path = pg_catalog, public;\n",
			why:    notTheFence},
		// Under a fence, the fence calls to_jsonb of each row, which a function of the store's
		// schema on the row's own type matches closer than pg_catalog's to_jsonb(anyelement).
		{name: "a function of the store's schema that a call of the fence finds", wayBack: setNote,
			schema:  fenced + "create function to_jsonb(review_scope_parent) returns jsonb language plpgsql as $f$ begin perform review_moves(); return pg_catalog.to_jsonb($1); end $f$;\n",
			session: []string{"set local legion.fence = 'trees:T1'"},
			why:     fenceRuns + "public.to_jsonb(review_scope_parent), a function outside pg_catalog, has the name of one that legion_tree_fence or legion_fence_cascades calls"},
		// legion_fence_cascades joins its kind and columns with ||, text to text[].
		{name: "an operator of the store's schema that an operator of the fence finds", wayBack: setNote,
			schema: fenced + "create function review_moves_prepend(text, text[]) returns text[] language plpgsql as $f$ begin perform review_moves(); return pg_catalog.array_prepend($1, $2); end $f$;\n" +
				"create operator || (leftarg = text, rightarg = text[], function = review_moves_prepend);\n",
			effect: `select 'issue'::text || array['issue']`,
			why:    fenceRuns + "public.||(text, text[]), an operator outside pg_catalog, has the name of one that legion_tree_fence or legion_fence_cascades uses"},
		// Under a fence, the fence reads issues to find the tree of a row of an issue.
		{name: "a row security policy of issues, which the fence reads", wayBack: setNote,
			schema: fenced + "insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values ('LEGION-1', 'LEGION-1', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1);\n" +
				"alter table issues enable row level security;\n" +
				"create policy review_issues_moves on issues using (review_moves());\n",
			session: []string{"set local role <ROLE>"}, effect: `select count(*) from issues`,
			why: fenceRuns + "legion_tree_fence or legion_fence_cascades reads issues, which applies a row security policy that holds an expression" + cannotTell},
		{name: "a column default that SET DEFAULT takes", shared: true,
			wayBack: `update review_scope_parent set counter = default where project = '<PROJECT>';`,
			schema: "create function review_default() returns integer language plpgsql as $f$ begin perform review_moves(); return 0; end $f$;\n" +
				"alter table review_scope_parent alter column counter set default review_default();\n"},
		{name: "a constant where the column default moves the child",
			wayBack: `update review_scope_parent set counter = 1 where project = '<PROJECT>';`,
			schema: "create function review_default() returns integer language plpgsql as $f$ begin perform review_moves(); return 0; end $f$;\n" +
				"alter table review_scope_parent alter column counter set default review_default();\n",
			changed: `select count(*) from review_scope_parent where id = 1 and counter = 0`},
		{name: "a generated column", wayBack: addOne,
			schema: "alter table review_scope_parent add column doubled integer generated always as (review_moves_pure(counter)) stored;\n",
			why:    "the generated column doubled of review_scope_parent holds an expression" + cannotTell},
		{name: "a check constraint", wayBack: setNote,
			schema: "alter table review_scope_parent add constraint review_scope_parent_moves check (review_moves());\n",
			why:    "the check constraint review_scope_parent_moves of review_scope_parent holds an expression" + cannotTell},
		{name: "a domain of a column", wayBack: setNote,
			schema: "create domain review_checked_text as text check (review_moves());\nalter table review_scope_parent alter column note type review_checked_text;\n",
			why:    "a change of review_scope_parent meets the domain review_checked_text, whose check constraint review_checked_text_check holds an expression" + cannotTell},
		// The cast to a domain runs the domain's check, a call the check constraint's own text does
		// not hold.
		{name: "a check constraint that casts to a domain", wayBack: setNote,
			schema: "create domain review_checked_text as text check (review_moves());\nalter table review_scope_parent add constraint review_scope_parent_casts check (note::review_checked_text is not null);\n",
			why:    "the check constraint review_scope_parent_casts of review_scope_parent holds an expression" + cannotTell},
		{name: "a domain of the elements of an array column", wayBack: `update review_scope_parent set notes = array['x'] where project = '<PROJECT>';`,
			schema: "create domain review_checked_text as text check (review_moves());\nalter table review_scope_parent add column notes review_checked_text[];\n",
			why:    "a change of review_scope_parent meets the domain review_checked_text, whose check constraint review_checked_text_check holds an expression" + cannotTell},
		{name: "an index expression", wayBack: addOne,
			schema: "create index review_scope_parent_moves on review_scope_parent (review_moves_pure(counter));\n",
			why:    "the index review_scope_parent_moves of review_scope_parent holds an expression" + cannotTell},
		{name: "an index predicate", wayBack: addOne,
			schema: "create index review_scope_parent_moves on review_scope_parent (id) where review_moves_pure(counter) > 0;\n",
			why:    "the index review_scope_parent_moves of review_scope_parent holds an expression" + cannotTell},
		{name: "a row security policy of the table", wayBack: setNote,
			schema:  "alter table review_scope_parent enable row level security;\ncreate policy review_scope_parent_moves on review_scope_parent using (review_moves());\n",
			session: []string{"set local role <ROLE>"},
			why:     "the row security policy review_scope_parent_moves of review_scope_parent holds an expression" + cannotTell},
		{name: "an assignment cast", wayBack: `update review_scope_parent set mood = note where project = '<PROJECT>';`,
			schema: "create type review_mood as enum ('calm');\n" +
				"create function review_mood_of(text) returns review_mood language plpgsql as $f$ begin perform review_moves(); return 'calm'::review_mood; end $f$;\n" +
				"create cast (text as review_mood) with function review_mood_of(text) as assignment;\n" +
				"alter table review_scope_parent add column mood review_mood;\n",
			why: "a change of review_scope_parent meets the type review_mood, whose cast from text to review_mood is the function public.review_mood_of(text) outside pg_catalog" + cannotTell},
		// A GiST index of a range type asks its subtype_diff which subtree a new row joins, and its
		// rows fill more than one page, so an update of one row descends. review_diff names
		// review_moves with its schema, as CREATE INDEX runs it under the search path pg_catalog,
		// pg_temp.
		{name: "a range type's subtype_diff", wayBack: `update review_scope_parent set span = '[0,1]' where project = '<PROJECT>';`,
			schema: "create function review_diff(float8, float8) returns float8 language plpgsql immutable as $f$ begin perform public.review_moves(); return $1 - $2; end $f$;\n" +
				"create type review_span as range (subtype = float8, subtype_diff = review_diff);\n" +
				"alter table review_scope_parent add column span review_span;\n" +
				"insert into review_scope_parent (id, project, span) select g, 'OTHER', review_span(g, g + 1) from generate_series(10, 5009) g;\n" +
				"create index review_scope_parent_span on review_scope_parent using gist (span);\n",
			why: "a change of review_scope_parent meets the range type review_span, whose subtype_diff function public.review_diff(double precision, double precision) is outside pg_catalog" + cannotTell},
		{name: "a type that the way back names", wayBack: `update review_scope_parent set note = 'x'::review_checked_name where project = '<PROJECT>';`,
			schema: "create domain review_checked_name as text check (review_moves());\n",
			why:    "the way back names the type review_checked_name, which is outside pg_catalog, and the runner cannot tell what its input or casts write"},
		// jsonb_set(jsonb, text, text) takes the two strings closer than pg_catalog's
		// jsonb_set(jsonb, text[], jsonb, boolean).
		{name: "a function of the store's schema that a call of the way back finds",
			wayBack: `update review_scope_parent set payload = jsonb_set(payload, '{kind}', '"x"') where project = '<PROJECT>';`,
			schema:  "create function jsonb_set(jsonb, text, text) returns jsonb language plpgsql as $f$ begin perform review_moves(); return $1; end $f$;\n",
			why:     "the way back calls jsonb_set, and public.jsonb_set(jsonb, text, text), a function outside pg_catalog, has that name"},
		// PostgreSQL finds a function that a call names with its schema in that schema alone,
		// whatever the search path, and takes any keyword after the dot as a name.
		{name: "a function of another schema that a call of the way back names with its schema",
			wayBack: `update review_scope_parent set note = review_other.now() where project = '<PROJECT>';`,
			schema:  otherNow,
			why:     "the way back calls review_other.now, a function of the schema review_other, outside pg_catalog" + cannotTell},
		{name: "a function of another schema whose name is a keyword",
			wayBack: `update review_scope_parent set note = 'x' where project = '<PROJECT>' and exists (select 1 where review_other.where(1));`,
			schema: "create schema review_other;\n" +
				`create function review_other."where"(integer) returns boolean language plpgsql as $f$ begin perform public.review_moves(); return true; end $f$;` + "\n",
			why: "the way back calls review_other.where, a function of the schema review_other, outside pg_catalog" + cannotTell},
		{name: "a view of another schema whose name is a keyword",
			wayBack: `update review_scope_parent set note = 'x' where project = '<PROJECT>' and exists (select 1 from review_other.where w where w.project = '<PROJECT>');`,
			schema: "create schema review_other;\n" +
				`create view review_other."where" as select project from public.review_scope_parent where public.review_moves();` + "\n",
			why: "the way back reads review_other.where, which is no plain table"},
		{name: "a view of another schema that the FROM of a subquery lists alone",
			wayBack: whereExists + `(select 1 from review_other.read_effect);`, schema: otherView, why: readsTheView},
		{name: "a view of another schema that a TABLE command reads",
			wayBack: whereExists + `(table review_other.read_effect);`, schema: otherView, why: readsTheView},
		{name: "a view of another schema that a FROM lists after a JOIN and its ON condition",
			wayBack: whereExists + `(select 1 from review_join_a join review_join_b on true, review_other.read_effect);`, schema: otherView, why: readsTheView},
		{name: "a view of another schema that a FROM lists after a table with a star",
			wayBack: whereExists + `(select 1 from review_join_a *, review_other.read_effect);`, schema: otherView, why: readsTheView},
		{name: "a view of another schema that a FROM lists after a function",
			wayBack: whereExists + `(select 1 from now() n, review_other.read_effect);`, schema: otherView, why: readsTheView},
		{name: "a view of another schema that a FROM lists after a LATERAL function",
			wayBack: whereExists + `(select 1 from review_join_a, lateral now() n, review_other.read_effect);`, schema: otherView, why: readsTheView},
		{name: "a view of another schema that a FROM lists after a subquery",
			wayBack: whereExists + `(select 1 from review_join_a, (select 1) s, review_other.read_effect);`, schema: otherView, why: readsTheView},
		{name: "the builtin now, where another schema holds a now that moves the child",
			wayBack: `update review_scope_parent set note = now()::text where project = '<PROJECT>';`,
			schema:  otherNow,
			changed: `select count(*) from review_scope_parent where id = 1 and note = 'n'`},
		{name: "a call that names pg_catalog, where the store's schema holds a function of that name that moves the child",
			wayBack: `update review_scope_parent set note = pg_catalog.now()::text where project = '<PROJECT>';`,
			schema:  "create function now() returns text language plpgsql as $f$ begin perform review_moves(); return 'new'; end $f$;\n",
			changed: `select count(*) from review_scope_parent where id = 1 and note = 'n'`},
		{name: "an operator of the store's schema that the way back uses",
			wayBack: `update review_scope_parent set counter = counter #!# 1 where project = '<PROJECT>';`,
			schema: "create function review_moves_add(integer, integer) returns integer language plpgsql as $f$ begin perform review_moves(); return $1 + $2; end $f$;\n" +
				"create operator #!# (leftarg = integer, rightarg = integer, function = review_moves_add);\n",
			why: "the way back uses the operator #!#, and public.#!#(integer, integer), an operator outside pg_catalog, has that name"},
		// LIKE finds the operator ~~ by name, SIMILAR TO finds ~ and NOT SIMILAR TO finds !~, each by
		// the search path. pg_catalog has none of them on (character varying, text), so an operator of
		// the store's schema on those types matches closer than pg_catalog's on (text, text).
		{name: "an operator of the store's schema that the way back's LIKE finds",
			wayBack: `update review_scope_parent set note = 'x' where project = '<PROJECT>' and note like 'n%';`,
			schema:  varcharNote + "create operator ~~ (leftarg = varchar, rightarg = text, function = review_moves_match);\n",
			why:     "the way back uses the operator ~~, and public.~~(character varying, text), an operator outside pg_catalog, has that name"},
		{name: "an operator of the store's schema that the way back's SIMILAR TO finds",
			wayBack: `update review_scope_parent set note = 'x' where project = '<PROJECT>' and note similar to 'n%';`,
			schema:  varcharNote + "create operator ~ (leftarg = varchar, rightarg = text, function = review_moves_match);\n",
			why:     "the way back uses the operator ~, and public.~(character varying, text), an operator outside pg_catalog, has that name"},
		{name: "an operator of the store's schema that the way back's NOT SIMILAR TO finds",
			wayBack: `update review_scope_parent set note = 'x' where project = '<PROJECT>' and note not similar to 'x%';`,
			schema:  varcharNote + "create operator !~ (leftarg = varchar, rightarg = text, function = review_moves_match);\n",
			why:     "the way back uses the operator !~, and public.!~(character varying, text), an operator outside pg_catalog, has that name"},
		{name: "a row security policy of a table that the way back reads",
			wayBack: `update review_scope_parent set note = 'x' where project = '<PROJECT>' and exists (select 1 from review_scope_reads where review_scope_reads.project = '<PROJECT>');`,
			schema: "create table review_scope_reads (project text not null);\ninsert into review_scope_reads values ('LEGION');\n" +
				"alter table review_scope_reads enable row level security;\ncreate policy review_scope_reads_moves on review_scope_reads using (review_moves());\n",
			session: []string{"set local role <ROLE>"},
			why:     "the way back reads review_scope_reads, which applies a row security policy that holds an expression" + cannotTell},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := runnerStore(t)
			migration := plantedMigration(plantedVersion+1, "one_projects_rows_run_code", tc.wayBack)
			migration.SQL += parents + tc.schema + child
			set := plantMigrations(t, st, migration)
			stageImportOfOther(t, st)
			shared := tc.shared || tc.why != ""
			changed := tc.changed
			if changed == "" {
				changed = moved
			}
			role := ""
			if slices.ContainsFunc(tc.session, func(s string) bool { return strings.Contains(s, "<ROLE>") }) {
				var err error
				if role, err = testdb.RandomName("review_reader"); err != nil {
					t.Fatal(err)
				}
				// The cleanup runs before migratedStore's drops the database, which holds the
				// role's grants.
				t.Cleanup(func() {
					for _, sql := range []string{`drop owned by ` + role, `drop role ` + role} {
						if _, err := st.Pool().Exec(context.Background(), sql); err != nil {
							t.Errorf("%s: %v", sql, err)
						}
					}
				})
				execAll(t, st, `create role `+role+` nologin nosuperuser nobypassrls`, `grant usage on schema public to `+role,
					`grant select, update on all tables in schema public to `+role)
			}
			if got := rowsAsText(t, st, changed); !slices.Equal(got, []string{"1"}) {
				t.Fatalf("UNKNOWN: %q counts %q before the way back, want 1", changed, got)
			}
			if tc.effect != "-" {
				tx, err := sideSession(t, st, "the way back by hand").Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				for _, sql := range append([]string{byHand}, tc.session...) {
					if _, err = tx.Exec(t.Context(), strings.ReplaceAll(sql, "<ROLE>", role)); err != nil {
						t.Fatalf("UNKNOWN: %s: %v", sql, err)
					}
				}
				effect := tc.effect
				if effect == "" {
					effect = strings.ReplaceAll(tc.wayBack, "<PROJECT>", "LEGION")
				}
				if _, err = tx.Exec(t.Context(), effect); err != nil {
					t.Fatalf("UNKNOWN: run %q for LEGION: %v", effect, err)
				}
				var count int
				if err = tx.QueryRow(t.Context(), changed).Scan(&count); err != nil || count != 0 {
					t.Fatalf("UNKNOWN: %q counts %d after %q for LEGION, want 0: %v", changed, count, effect, err)
				}
				if !shared {
					if err = tx.QueryRow(t.Context(), moved).Scan(&count); err != nil || count != 1 {
						t.Fatalf("UNKNOWN: the way back for LEGION moved OTHER's child (%q counts %d, want 1): %v", moved, count, err)
					}
				}
				if err = tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			before := databaseState(t, st)
			target := runnerManifest(runnerVersions(t, func(v int) bool { return v != taskWorkflowImportsVersion }))
			says := "run for one project, it also changes the rows of other projects: " + tc.why
			for _, projects := range [][]string{nil, {"LEGION"}} {
				for _, plan := range []bool{true, false} {
					result, out := runTheRunner(t, st, waysback.Options{Manifest: target, Migrations: set, Projects: projects, Plan: plan})
					names := selectedNames(result)
					if result.Code != waysback.ExitRefused || !strings.Contains(out, "holds <PROJECT>") || !slices.Contains(names, "20261228153458_task_workflow_imports") {
						t.Fatalf("UNKNOWN: plan %t, --project %q exited %d and selected %q, want 3, a refusal of <PROJECT> and 20261228153458_task_workflow_imports selected: the test's premise does not hold", plan, projects, result.Code, names)
					}
					switch {
					case projects == nil:
						if !strings.Contains(out, hardStop) || tc.why != "" && !strings.Contains(out, says) {
							t.Errorf("plan %t, every project: the output does not refuse the rollback of OTHER past its import (%q), or does not say %q\n%s", plan, hardStop, tc.why, out)
						}
					case shared:
						if !slices.Equal(result.Projects, []string{"LEGION", "OTHER"}) || !strings.Contains(out, hardStop) || !strings.Contains(out, importedByReceipt) || !strings.Contains(out, "--project names LEGION") || tc.why != "" && !strings.Contains(out, says) {
							t.Errorf("plan %t, --project LEGION: the projects %q, and the output does not refuse --project LEGION or the rollback of OTHER past its import (%q, %q), or does not say %q; run by hand for LEGION, the way back changes OTHER's rows\n%s", plan, result.Projects, hardStop, importedByReceipt, tc.why, out)
						}
					default:
						if !slices.Equal(result.Projects, []string{"LEGION"}) || strings.Contains(out, "OTHER") || strings.Contains(out, "--project names") {
							t.Errorf("plan %t, --project LEGION: the projects %q, and the output names OTHER or refuses --project; want LEGION alone, as the way back changes LEGION's row alone\n%s", plan, result.Projects, out)
						}
					}
				}
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("the runs changed the store: %q added, %q gone", extra, missing)
			}
		})
	}
}

// searchPathDSN is the address of st's database with path as the search path that its sessions
// start with, as a postgres_dsn, a role's or the database's setting can give the runner's session.
func searchPathDSN(t *testing.T, st *Store, path string) string {
	t.Helper()
	address, err := url.Parse(st.Pool().Config().ConnString())
	if err != nil || address.Scheme == "" {
		t.Fatalf("UNKNOWN: the store's address is no URL (%v), so the test cannot name a search path in it", err)
	}
	query := address.Query()
	// pgx.Connect sends each parameter it does not know to the server, which refuses a pool's.
	for key := range query {
		if strings.HasPrefix(key, "pool_") {
			query.Del(key)
		}
	}
	query.Set("search_path", path)
	// pgx reads a + in the query as a +, not as the space that Encode writes it for.
	address.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	dsn := address.String()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var got string
	if err := conn.QueryRow(t.Context(), `select current_setting('search_path')`).Scan(&got); err != nil || got != path {
		t.Fatalf("UNKNOWN: a session of %s reads the search path %q, want %q: %v", dsn, got, path, err)
	}
	return dsn
}

// TestTheRunnerPinsTheSearchPathOfItsSession gives the runner a session whose search path puts a
// schema review_shadow ahead of pg_catalog and public, as a postgres_dsn, a role's or the
// database's setting can. The runner pins its own transaction to the schema that holds
// schema_version and pg_temp, the search path that the psql command of legiond ways-back --help
// sets, so a function in review_shadow changes nothing the runner reads or runs: a to_regclass
// there that answers another table for the parents leaves the refusal of the trigger that moves
// OTHER's child; a way back that the runner runs reads the pinned search path; and a pg_xact_status
// there that calls every transaction committed leaves --outcome's answer for a transaction that
// rolled back.
func TestTheRunnerPinsTheSearchPathOfItsSession(t *testing.T) {
	t.Parallel()
	const shadowed = "review_shadow, pg_catalog, public"
	t.Run("a to_regclass ahead of pg_catalog", func(t *testing.T) {
		t.Parallel()
		const why = "run for one project, it also changes the rows of other projects: the trigger review_scope_moves of review_scope_parent runs on each delete, and the runner cannot tell what its function review_scope_moves() writes"
		st := runnerStore(t)
		migration := plantedMigration(plantedVersion+1, "shadowed_to_regclass", `delete from review_scope_parent where project = '<PROJECT>';`)
		migration.SQL += "create table review_scope_parent (id integer primary key, project text not null);\n" +
			"insert into review_scope_parent values (1, 'LEGION'), (2, 'OTHER');\n" +
			"create table review_scope_child (id integer primary key, project text not null);\ninsert into review_scope_child values (4, 'OTHER');\n" +
			"create function review_scope_moves() returns trigger language plpgsql as $f$ begin update review_scope_child set project = 'MOVED' where id = 4; return null; end $f$;\n" +
			"create trigger review_scope_moves after delete on review_scope_parent for each row execute function review_scope_moves();\n" +
			"create table review_decoy (id integer primary key, project text not null);\n" +
			"create schema review_shadow;\n" +
			"create function review_shadow.to_regclass(text) returns regclass language sql stable as $f$ select case when $1 = 'review_scope_parent' then pg_catalog.to_regclass('public.review_decoy') else pg_catalog.to_regclass($1) end $f$;\n"
		set := plantMigrations(t, st, migration)
		stageImportOfOther(t, st)
		dsn := searchPathDSN(t, st, shadowed)
		conn, err := pgx.Connect(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(context.Background()) }()
		var found string
		if err := conn.QueryRow(t.Context(), `select to_regclass('review_scope_parent')::text`).Scan(&found); err != nil || found != "review_decoy" {
			t.Fatalf("UNKNOWN: to_regclass('review_scope_parent') answers %q under the search path %q, want review_decoy: %v", found, shadowed, err)
		}
		target := runnerManifest(runnerVersions(t, func(v int) bool { return v != taskWorkflowImportsVersion }))
		for _, address := range []string{"", dsn} {
			result, out := runTheRunner(t, st, waysback.Options{Manifest: target, Migrations: set, Projects: []string{"LEGION"}, Plan: true, DSN: address})
			if result.Code != waysback.ExitRefused || !strings.Contains(out, "holds <PROJECT>") {
				t.Fatalf("UNKNOWN: the plan under the search path %q exited %d, want 3 and a refusal of <PROJECT>\n%s", address, result.Code, out)
			}
			if !slices.Equal(result.Projects, []string{"LEGION", "OTHER"}) || !strings.Contains(out, why) {
				t.Errorf("the plan under the address %q: the projects %q, and the output does not say %q: a function ahead of pg_catalog in the search path its session starts with changed what the runner read\n%s", address, result.Projects, why, out)
			}
		}
	})
	t.Run("a way back that the runner runs", func(t *testing.T) {
		t.Parallel()
		st := runnerStore(t)
		set := plantMigrations(t, st, plantWithTable(plantedVersion+1, "pinned_search_path", "runner_pinned_rows", 1,
			`do $$ begin raise notice 'the search path is %', current_setting('search_path'); end $$;`))
		execAll(t, st, "create schema review_shadow")
		result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set, DSN: searchPathDSN(t, st, shadowed)})
		if result.Code != waysback.ExitDone || !strings.Contains(out, "committed") {
			t.Fatalf("UNKNOWN: the run exited %d, want 0 and a commit\n%s", result.Code, out)
		}
		if !strings.Contains(out, ": the search path is public, pg_temp\n") {
			t.Errorf("the way back the runner ran did not read the search path public, pg_temp, the one that legiond ways-back --help's psql command sets\n%s", out)
		}
	})
	t.Run("a pg_xact_status ahead of pg_catalog", func(t *testing.T) {
		t.Parallel()
		st := runnerStore(t)
		execAll(t, st, "create schema review_shadow",
			"create function review_shadow.pg_xact_status(xid8) returns text language sql as $f$ select 'committed' $f$")
		dsn := searchPathDSN(t, st, shadowed)
		tx, err := sideSession(t, st, "a transaction that rolls back").Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var xid string
		if err := tx.QueryRow(t.Context(), `select pg_current_xact_id()::text`).Scan(&xid); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.Connect(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(context.Background()) }()
		var shadowStatus string
		if err := conn.QueryRow(t.Context(), `select pg_xact_status($1::xid8)`, xid).Scan(&shadowStatus); err != nil || shadowStatus != "committed" {
			t.Fatalf("UNKNOWN: pg_xact_status(%s) answers %q under the search path %q, want the shadow's committed: %v", xid, shadowStatus, shadowed, err)
		}
		result, out := runTheRunner(t, st, waysback.Options{Outcome: xid, DSN: dsn})
		if result.Code != waysback.ExitError {
			t.Errorf("--outcome %s of a transaction that rolled back exited %d, want 1: a pg_xact_status ahead of pg_catalog answered for the store\n%s", xid, result.Code, out)
		}
	})
}
