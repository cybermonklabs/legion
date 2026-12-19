package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// stopCauseVersion is the version of the migration this file tests, so the test can migrate through
// everything before it whatever lands beside it.
const stopCauseVersion = 20261219212319

// stopCauseRelease names the release whose way back the migration's header carries, as a failure to
// read that block names it.
const stopCauseRelease = "the release whose stopped task records its cause"

// stopCauses is each task of LEGION-208, its state and the cause of its stop, as text in task id
// order.
const stopCauses = `select task || ' ' || state || ' ' || quote_literal(stop_cause) from plan_tasks where issue = 'LEGION-208' order by task`

// The words of a lost role's stop and of a lost model's, as workflow's Walk.lostWork writes them
// into plan_tasks.stopped_reason, and the owner's stop and the stop of a failed step with no step to
// return to, as workflow's taskStopped and stopUnreturned write theirs.
const (
	lostRoleReason   = "step 2 names the role auditor, which the deployment no longer defines"
	lostModelReason  = "step 1 names the role designer, whose model gpt-9 the deployment no longer lists; it lists claude-opus"
	ownerReason      = "task a of LEGION-208 was stopped by its owner"
	unreturnedReason = "step 1 (tester) failed and no earlier step of the type implementation can take the work"
)

// 20261219212319 records why each stopped task is held: its owner's stop, or the loss of its step's
// role or model to the deployment, the two causes the workflow core holds a task for. The test
// migrates through stopCauseVersion-1 and seeds a plan by plain SQL: tasks stopped by their owner,
// by a lost role, by a lost model and by a failed step with no step to return to, a running task, a
// task held escalated and a task that left the workflow after its stop. The migration gives each
// stopped task its cause, a lost role's or model's where its reason is in the words lostWork
// writes, and the owner's for every other stop, and no other task a cause. The table refuses an
// unknown cause and a cause on a task that is not stopped. The way back drops the column and the
// constraint and deletes the version row, the tasks standing where they stood, and Migrate adds the
// column again and gives each stopped task its cause once more. The test reruns only the way-back
// block with its column already gone, then after dropping plan_tasks.
//
// The fault it catches is a stop the migration reads for the wrong cause, a lost role's stop read as
// the owner's among them (its control: the owner's stop, which reads as the owner's).
func TestMigrationStopCauseGivesEachStoppedTaskItsCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, stopCauseVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatalf("record the plan of LEGION-208 before the migration: %v", err)
	}
	for _, task := range []struct{ id, state, reason, hold string }{
		{"a", "stopped", ownerReason, ""},
		{"b", "stopped", lostRoleReason, ""},
		{"c", "stopped", lostModelReason, ""},
		{"d", "stopped", unreturnedReason, ""},
		{"e", "running", "", ""},
		{"f", "held", "", "escalated"},
		{"g", "left", lostRoleReason, ""},
		{"h", "stopped", "task step 2 names the role auditor, which the deployment no longer defines of LEGION-208 was stopped by its owner", ""},
	} {
		if err := exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, stopped_reason, hold_reason, running_kind, position)
			values ('LEGION-208', 1, $1, 1, 'Build the widget.', $2, $3, $4, 'step', 1)`, task.id, task.state, task.reason, task.hold); err != nil {
			t.Fatalf("record task %s of LEGION-208 before the migration: %v", task.id, err)
		}
	}
	if err := exec("update plan_tasks set stop_cause = ''"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update plan_tasks set stop_cause before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}

	migrateThrough(t, st, stopCauseVersion)
	migrated := []string{
		"a stopped 'owner'",
		"b stopped 'lost_role'",
		"c stopped 'lost_role'",
		"d stopped 'owner'",
		"e running ''",
		"f held ''",
		"g left ''",
		"h stopped 'owner'",
	}
	if got := rowsAsText(t, st, stopCauses); !slices.Equal(got, migrated) {
		t.Fatalf("the tasks after the migration = %v, want %v", got, migrated)
	}
	if err := exec(`update plan_tasks set stop_cause = 'unreturned' where task = 'a'`); !refusedBy(err, "23514", "plan_tasks_stop_cause_check") {
		t.Errorf("a stop of no cause the core holds = %v, want the check plan_tasks_stop_cause_check to refuse it (23514)", err)
	}
	// This release names the cause when it stops a task and clears it when it moves one.
	if err := exec(`update plan_tasks set state = 'stopped', stopped_reason = $1, stop_cause = 'lost_role', hold_reason = '' where task = 'e'`, lostRoleReason); err != nil {
		t.Fatalf("the stop of task e after the migration = %v, want it written", err)
	}
	if err := exec(`update plan_tasks set state = 'stopped', stopped_reason = $1, stop_cause = 'owner', hold_reason = '' where task = 'f'`, ownerReason); err != nil {
		t.Fatalf("the stop of task f after the migration = %v, want it written", err)
	}
	if err := exec(`update plan_tasks set state = 'running', stopped_reason = '', stop_cause = '', hold_reason = '' where task = 'b'`); err != nil {
		t.Fatalf("the release before's move of task b out of its stop after the migration = %v, want it written", err)
	}
	if err := exec(`update plan_tasks set stop_cause = 'owner' where task = 'c'`); err != nil {
		t.Fatalf("this release's own cause on task c = %v, want it written", err)
	}
	if err := exec(`update plan_tasks set stop_cause = 'owner' where task = 'g'`); !refusedBy(err, "23514", "plan_tasks_stop_cause_check") {
		t.Fatalf("a cause on task g, which left the workflow, = %v, want the constraint to refuse it", err)
	}
	written := []string{
		"a stopped 'owner'",
		"b running ''",
		"c stopped 'owner'",
		"d stopped 'owner'",
		"e stopped 'lost_role'",
		"f stopped 'owner'",
		"g left ''",
		"h stopped 'owner'",
	}
	if got := rowsAsText(t, st, stopCauses); !slices.Equal(got, written) {
		t.Fatalf("the tasks after the writes = %v, want %v", got, written)
	}

	wayBack := wayBackOf(t, stopCauseVersion, stopCauseRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	if err := exec(`update plan_tasks set stop_cause = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of plan_tasks.stop_cause after the way back = %v, want the column gone", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = $1`, stopCauseVersion); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	if err := exec(`update plan_tasks set state = 'stopped', stopped_reason = $1 where task = 'b'`, lostModelReason); err != nil {
		t.Fatalf("the release before's stop of task b after the way back = %v, want it written", err)
	}

	migrateThrough(t, st, stopCauseVersion)
	rolled := []string{
		"a stopped 'owner'",
		"b stopped 'lost_role'",
		"c stopped 'lost_role'",
		"d stopped 'owner'",
		"e stopped 'lost_role'",
		"f stopped 'owner'",
		"g left ''",
		"h stopped 'owner'",
	}
	if got := rowsAsText(t, st, stopCauses); !slices.Equal(got, rolled) {
		t.Fatalf("the tasks after the roll forward = %v, want %v", got, rolled)
	}

	if err := exec(wayBack); err != nil {
		t.Fatalf("run the way back to drop the column again: %v", err)
	}
	if err := exec(`drop table plan_tasks cascade`); err != nil {
		t.Fatalf("drop plan_tasks as the way back of 20261117034837 does: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back once plan_tasks is gone: %v, want each statement to run with no error", err)
	}
}

func stopCauseFixture(t *testing.T, state, cause, reason string) *Store {
	t.Helper()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, stopCauseVersion)
	if _, err := st.Pool().Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, stopped_reason, stop_cause, running_kind, position)
		values ('LEGION-208', 1, 'a', 1, 'Build the widget.', $1, $2, $3, 'step', 1)`, state, reason, cause); err != nil {
		t.Fatal(err)
	}
	return st
}

func assertNoStopCauseMarker(t *testing.T, st *Store) {
	t.Helper()
	if got := rowsAsText(t, st, `select count(*)::text from plan_tasks where position(chr(1) in stop_cause) > 0`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("stored stop causes contain a temporary marker: %v", got)
	}
}

func TestMigrationStopCauseTriggersRunInOrder(t *testing.T) {
	t.Parallel()
	st := stopCauseFixture(t, "stopped", "owner", ownerReason)
	got := rowsAsText(t, st, `select tgname from pg_trigger where tgrelid = 'plan_tasks'::regclass and not tgisinternal
		and tgname like 'plan_tasks_%_stop_cause' order by tgname`)
	want := []string{"plan_tasks_10_explicit_stop_cause", "plan_tasks_20_normalize_stop_cause"}
	if !slices.Equal(got, want) {
		t.Fatalf("the stop cause triggers in execution order = %v, want %v", got, want)
	}
	assertNoStopCauseMarker(t, st)
}

// An earlier daemon can share a database with a daemon of this release. Its writes do not name
// stop_cause; this control records whether those writes remain usable after the migration.
func TestMigrationStopCauseAllowsThePreviousReleaseToWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state, cause, reason, write, nextReason, wantState, wantCause string
	}{
		{"stop a running task", "running", "", "", `update plan_tasks set state = 'stopped', stopped_reason = $1 where task = 'a'`, lostRoleReason, "stopped", "lost_role"},
		{"move a stopped task", "stopped", "owner", ownerReason, `update plan_tasks set state = 'running', stopped_reason = '' where task = 'a' and $1 <> ''`, lostRoleReason, "running", ""},
		{"stop an owner-stopped task for a lost role", "stopped", "owner", ownerReason, `update plan_tasks set state = 'stopped', stopped_reason = $1 where task = 'a'`, lostRoleReason, "stopped", "lost_role"},
		{"stop a lost-role task by its owner", "stopped", "lost_role", lostRoleReason, `update plan_tasks set state = 'stopped', stopped_reason = $1 where task = 'a'`, ownerReason, "stopped", "owner"},
		{"unknown reason is not a lost role", "stopped", "lost_role", lostRoleReason, `update plan_tasks set stopped_reason = $1 where task = 'a'`, "unrecognized stop", "stopped", "owner"},
		{"re-stop for the same lost-role reason", "stopped", "owner", lostRoleReason, `update plan_tasks set state = 'stopped', stopped_reason = $1 where task = 'a'`, lostRoleReason, "stopped", "lost_role"},
		{"re-stop for the same owner reason", "stopped", "lost_role", ownerReason, `update plan_tasks set state = 'stopped', stopped_reason = $1 where task = 'a'`, ownerReason, "stopped", "owner"},
		{"unrelated legacy write leaves an explicit cause alone", "stopped", "owner", lostRoleReason, `update plan_tasks set block_text = $1 where task = 'a'`, "changed", "stopped", "owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := stopCauseFixture(t, tc.state, tc.cause, tc.reason)
			if _, err := st.Pool().Exec(ctx, tc.write, tc.nextReason); err != nil {
				t.Fatalf("the previous release's write failed: %v", err)
			}
			got := rowsAsText(t, st, stopCauses)
			want := []string{"a " + tc.wantState + " '" + tc.wantCause + "'"}
			if !slices.Equal(got, want) {
				t.Fatalf("the task after the previous release's write = %v, want %v", got, want)
			}
			assertNoStopCauseMarker(t, st)
		})
	}
}

// Explicit updates must retain their supplied cause even when the value is unchanged or the reason
// looks like the other kind of stop. Invalid explicit values must reach the table's constraint.
func TestMigrationStopCausePreservesExplicitUpdates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, initialCause, initialReason, nextCause, nextReason, want string
	}{
		{"unchanged owner", "owner", ownerReason, "owner", lostRoleReason, "owner"},
		{"unchanged lost role", "lost_role", lostRoleReason, "lost_role", ownerReason, "lost_role"},
		{"changed to owner", "lost_role", lostRoleReason, "owner", lostRoleReason, "owner"},
		{"changed to lost role", "owner", ownerReason, "lost_role", ownerReason, "lost_role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := stopCauseFixture(t, "stopped", tc.initialCause, tc.initialReason)
			if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set stopped_reason = $1, stop_cause = $2 where task = 'a'`,
				tc.nextReason, tc.nextCause); err != nil {
				t.Fatal(err)
			}
			if got := rowsAsText(t, st, stopCauses); !slices.Equal(got, []string{"a stopped '" + tc.want + "'"}) {
				t.Fatalf("the explicit stop reads %v, want cause %q", got, tc.want)
			}
			assertNoStopCauseMarker(t, st)
		})
	}
	t.Run("invalid values", func(t *testing.T) {
		t.Parallel()
		st := stopCauseFixture(t, "stopped", "owner", ownerReason)
		for _, cause := range []string{"", "invalid", "\x010", "\x011owner"} {
			_, err := st.Pool().Exec(t.Context(), `update plan_tasks set stop_cause = $1 where task = 'a'`, cause)
			if !refusedBy(err, "23514", "plan_tasks_stop_cause_check") {
				t.Errorf("the explicit cause %q = %v, want the constraint to refuse it", cause, err)
			}
		}
		if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set stop_cause = null where task = 'a'`); err == nil {
			t.Error("an explicit null cause on update was accepted")
		}
		assertNoStopCauseMarker(t, st)
	})
	t.Run("invalid values on running task", func(t *testing.T) {
		t.Parallel()
		st := stopCauseFixture(t, "running", "", "")
		for _, cause := range []string{"owner", "invalid", "\x010", "\x011owner"} {
			_, err := st.Pool().Exec(t.Context(), `update plan_tasks set stop_cause = $1 where task = 'a'`, cause)
			if !refusedBy(err, "23514", "plan_tasks_stop_cause_check") {
				t.Errorf("the explicit cause %q on a running task = %v, want the constraint to refuse it", cause, err)
			}
		}
		assertNoStopCauseMarker(t, st)
	})
}

// INSERT cannot distinguish an omitted column from an explicit null; both are treated as legacy.
func TestMigrationStopCauseNormalizesLegacyInserts(t *testing.T) {
	t.Parallel()
	st := stopCauseFixture(t, "running", "", "")
	for _, tc := range []struct {
		id, state, columns, values, reason string
	}{
		{"b", "stopped", "", "", lostRoleReason},
		{"c", "stopped", ", stop_cause", ", null", ownerReason},
		{"d", "stopped", "", "", "an unknown historical reason"},
		{"j", "running", "", "", ""},
	} {
		sql := `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, stopped_reason, running_kind, position` + tc.columns +
			`) values ('LEGION-208', 1, $1, 1, 'Build the widget.', $2, $3, 'step', 1` + tc.values + `)`
		if _, err := st.Pool().Exec(t.Context(), sql, tc.id, tc.state, tc.reason); err != nil {
			t.Fatalf("insert task %s: %v", tc.id, err)
		}
	}
	want := []string{"a running ''", "b stopped 'lost_role'", "c stopped 'owner'", "d stopped 'owner'", "j running ''"}
	if got := rowsAsText(t, st, stopCauses); !slices.Equal(got, want) {
		t.Fatalf("the inserted tasks read %v, want %v", got, want)
	}
	for _, tc := range []struct{ id, state, cause string }{
		{"e", "stopped", ""},
		{"f", "stopped", "invalid"},
		{"g", "running", "invalid"},
		{"h", "stopped", "\x010"},
		{"i", "running", "\x011owner"},
	} {
		_, err := st.Pool().Exec(t.Context(), `insert into plan_tasks
			(issue, generation, task, plan_version, block_text, state, stopped_reason, running_kind, position, stop_cause)
			values ('LEGION-208', 1, $1, 1, 'Build the widget.', $2, 'stopped', 'step', 1, $3)`, tc.id, tc.state, tc.cause)
		if !refusedBy(err, "23514", "plan_tasks_stop_cause_check") {
			t.Errorf("insert %s with explicit cause %q = %v, want the constraint to refuse it", tc.state, tc.cause, err)
		}
	}
	assertNoStopCauseMarker(t, st)
}

// The two versions can update the same row concurrently. PostgreSQL must serialize them, and
// each trigger must judge its own statement's target list rather than a marker from the other.
func TestMigrationStopCauseSerializesConcurrentWriters(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, first, firstReason, second, secondReason, want string
	}{
		{"old then new", `update plan_tasks set state = 'stopped', stopped_reason = $1 where task = 'a'`, lostRoleReason,
			`update plan_tasks set stopped_reason = $1, stop_cause = 'owner' where task = 'a'`, lostRoleReason, "owner"},
		{"new then old", `update plan_tasks set state = 'stopped', stopped_reason = $1, stop_cause = 'owner' where task = 'a'`, ownerReason,
			`update plan_tasks set stopped_reason = $1 where task = 'a'`, lostRoleReason, "lost_role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := stopCauseFixture(t, "running", "", "")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			first, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer first.Rollback(context.Background())
			if _, err := first.Exec(ctx, tc.first, tc.firstReason); err != nil {
				t.Fatal(err)
			}
			second, release, err := st.Pool().acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			pid := second.Conn().PgConn().PID()
			done := make(chan error, 1)
			go func() {
				_, err := second.Exec(ctx, tc.second, tc.secondReason)
				done <- err
			}()
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			for {
				var blocked bool
				if err := st.Pool().QueryRow(ctx, `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("the second writer returned before the first released its row: %v", err)
				case <-ctx.Done():
					t.Fatal("the second writer did not block on the first")
				case <-ticker.C:
				}
			}
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if got := rowsAsText(t, st, stopCauses); !slices.Equal(got, []string{"a stopped '" + tc.want + "'"}) {
				t.Fatalf("the serialized writes read %v, want cause %q", got, tc.want)
			}
			assertNoStopCauseMarker(t, st)
		})
	}
}

// Old rows never recorded a cause, so a reason shaped like lostWork is not evidence of one.
func TestMigrationStopCauseDoesNotInferHistoricalCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, stopCauseVersion-1)
	if _, err := st.Pool().Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ task, reason string }{
		{"a", lostRoleReason}, {"b", lostModelReason}, {"c", ownerReason}, {"d", "unrecognized historical reason"},
	} {
		if _, err := st.Pool().Exec(ctx, `insert into plan_tasks
			(issue, generation, task, plan_version, block_text, state, stopped_reason, running_kind, position)
			values ('LEGION-208', 1, $1, 1, 'Build the widget.', 'stopped', $2, 'step', 1)`, tc.task, tc.reason); err != nil {
			t.Fatal(err)
		}
	}
	migrateThrough(t, st, stopCauseVersion)
	want := []string{"a stopped 'unknown'", "b stopped 'unknown'", "c stopped 'unknown'", "d stopped 'unknown'"}
	if got := rowsAsText(t, st, stopCauses); !slices.Equal(got, want) {
		t.Fatalf("historical stops read %v, want %v; reason text does not establish cause", got, want)
	}
}

// A legacy carried INSERT does not name the cause; it must take the source row's recorded cause,
// not guess from its reason. If no source is available it must remain unknown.
func TestMigrationStopCauseLegacyCarryUsesSourceOrUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sourceCause, reason, want string
		source                         bool
	}{
		{"source owner with lost-shaped reason", "owner", lostRoleReason, "owner", true},
		{"source lost role with owner-shaped reason", "lost_role", ownerReason, "lost_role", true},
		{"no source and lost-shaped reason", "owner", lostRoleReason, "unknown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := stopCauseFixture(t, "stopped", tc.sourceCause, tc.reason)
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 0)`); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ('LEGION-208', 2, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
				t.Fatal(err)
			}
			if !tc.source {
				if _, err := st.Pool().Exec(ctx, `delete from plan_tasks where issue = 'LEGION-208' and generation = 1 and task = 'a'`); err != nil {
					t.Fatal(err)
				}
			}
			if tc.source {
				_, err := st.Pool().Exec(ctx, `insert into plan_tasks
					(issue, generation, task, plan_version, block_text, state, stopped_reason, running_kind, position)
					select issue, 2, task, plan_version, block_text, state, stopped_reason, running_kind, position
					from plan_tasks where issue = 'LEGION-208' and generation = 1 and task = 'a'`)
				if err != nil {
					t.Fatal(err)
				}
			} else if _, err := st.Pool().Exec(ctx, `insert into plan_tasks
				(issue, generation, task, plan_version, block_text, state, stopped_reason, running_kind, position)
				values ('LEGION-208', 2, 'a', 1, 'Build the widget.', 'stopped', $1, 'step', 1)`, tc.reason); err != nil {
				t.Fatal(err)
			}
			var cause string
			if err := st.Pool().QueryRow(ctx, `select stop_cause from plan_tasks where issue = 'LEGION-208' and generation = 2 and task = 'a'`).Scan(&cause); err != nil {
				t.Fatal(err)
			}
			if cause != tc.want {
				t.Fatalf("the new row reads cause %q, want %q", cause, tc.want)
			}
		})
	}
}

// A legacy stop never names its cause. Its reason cannot prove either an owner stop or a lost role.
func TestMigrationStopCauseLegacyStopIsUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, state, cause, oldReason, reason string }{
		{"new stop with a lost-shaped reason", "running", "", "", lostRoleReason},
		{"new stop with an owner-shaped reason", "running", "", "", ownerReason},
		{"re-stop with unchanged lost-shaped reason", "stopped", "owner", lostRoleReason, lostRoleReason},
		{"re-stop with unchanged owner-shaped reason", "stopped", "lost_role", ownerReason, ownerReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := stopCauseFixture(t, tc.state, tc.cause, tc.oldReason)
			if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set state = 'stopped', stopped_reason = $1 where task = 'a'`, tc.reason); err != nil {
				t.Fatal(err)
			}
			if got := rowsAsText(t, st, stopCauses); !slices.Equal(got, []string{"a stopped 'unknown'"}) {
				t.Fatalf("the legacy stop reads %v, want unknown regardless of reason", got)
			}
		})
	}
}
