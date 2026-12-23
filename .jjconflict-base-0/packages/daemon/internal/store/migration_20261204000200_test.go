package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// stepWaitVersion is the version of the migration this file tests, so the test can migrate through
// everything before it whatever lands beside it.
const stepWaitVersion = 20261204000200

// stepWaitRelease names the release whose way back the migration's header carries, as a failure to
// read that block names it.
const stepWaitRelease = "the release whose step waits for its agent"

// releaseBeforesTask is the write of task $1 of LEGION-208's plan at generation 1 as the release
// before this one makes it: its record's PutPlan names these columns of plan_tasks and no other.
const releaseBeforesTask = `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, part_of, parent_ref,
	owner_role, merges, steps_by_default, state, stopped_reason, running_kind, position, pass, rounds, conflict_rounds, backward_moves, cap_told)
	values ('LEGION-208', 1, $1, 1, 'Build the gadget.', '{}', '', '', '', false, false, 'running', '', 'step', 1, 0, 0, 0, '{}', 0)`

// stepWaitStands is where each task of LEGION-208 stands, as text in task id order, by the columns
// the release before reads: its state, its place, its pass and its hold's reason.
const stepWaitStands = `select task || ' ' || state || ' at ' || running_kind || ' ' || position::text || ', pass ' || pass::text ||
	', hold ' || quote_literal(hold_reason) from plan_tasks where issue = 'LEGION-208' order by task`

// stepWaitWaits is what each step of LEGION-208 waits for, since when, and the reason its start
// kept, as text in task id order.
const stepWaitWaits = `select task || ' waits for ' || quote_literal(step_wait) || ' since ' || coalesce(step_wait_since::text, 'no moment') ||
	', started for ' || quote_literal(start_reason) from plan_tasks where issue = 'LEGION-208' order by task`

// 20261204000200 lets the step at a running task's place wait for its agent, since a moment, and
// keeps the reason of a start of that step that waits for its agent. The test migrates through
// stepWaitVersion-1, whose newest stamp is 20261204000100_task_held, and seeds a plan by plain SQL
// in those columns. step_wait is unknown before the migration, which is what shows the fixture's
// schema is below it. No
// release before this one wrote a wait, so each task the migration finds, running, held and stopped
// alike, keeps where it stands and reads no wait, no moment and no reason its start kept. A task as
// the release before writes it (its record's PutPlan, which names none of the three columns) is
// still written after the migration, and reads the same. The store refuses a wait of no kind this
// release has, a wait with no moment, and a moment with no wait. The way back the migration's header
// gives, run after task a's step waited for its agent with a reason its start was given, drops the
// three columns and deletes the version row, leaves each task where it stood, and the release
// before's write of a task lands after it. Migrate then adds the columns again, with no wait on any
// task. The test reruns only this way-back block with its columns already gone, then after
// dropping plan_tasks by plain SQL. These missing-object checks do not run a full release
// rollback.
//
// The fault it catches is a column added with no default, which refuses the release before's write
// of a task on a database the two releases share (its control: start_reason not null with no
// default, under which that write fails), and a way back that leaves a column standing.
func TestMigrationStepWaitLeavesEveryTaskWaitingForNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, stepWaitVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatalf("record the plan of LEGION-208 before the migration: %v", err)
	}
	for _, task := range []struct {
		id, state, hold string
		position        int
	}{
		{"a", "running", "", 2},
		{"b", "held", "escalated", 1},
		{"c", "stopped", "", 1},
	} {
		if err := exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, hold_reason, running_kind, position, pass)
			values ('LEGION-208', 1, $1, 1, 'Build the widget.', $2, $3, 'step', $4, 3)`, task.id, task.state, task.hold, task.position); err != nil {
			t.Fatalf("record task %s of LEGION-208 before the migration: %v", task.id, err)
		}
	}
	if err := exec("update plan_tasks set step_wait = ''"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update plan_tasks set step_wait before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}
	standsBefore := rowsAsText(t, st, stepWaitStands)

	// The migrate stops before 20261207052831_step_runs, which drops the columns of the task tree
	// the release before's write of a task names (releaseBeforesTask).
	migrateThrough(t, st, stepRunsVersion-1)
	if got := rowsAsText(t, st, stepWaitStands); !slices.Equal(got, standsBefore) {
		t.Fatalf("the tasks after the migration stand %v, want %v, where they stood", got, standsBefore)
	}
	if err := exec(releaseBeforesTask, "d"); err != nil {
		t.Fatalf("the release before's write of task d after the migration = %v, want it written: a database the two releases share takes the write of either", err)
	}
	noWait := []string{
		"a waits for '' since no moment, started for ''",
		"b waits for '' since no moment, started for ''",
		"c waits for '' since no moment, started for ''",
		"d waits for '' since no moment, started for ''",
	}
	if got := rowsAsText(t, st, stepWaitWaits); !slices.Equal(got, noWait) {
		t.Fatalf("the steps after the migration = %v, want %v: no release before this one wrote a wait", got, noWait)
	}
	for sql, constraint := range map[string]string{
		`update plan_tasks set step_wait = 'review', step_wait_since = now() where task = 'a'`: "plan_tasks_step_wait_check",
		`update plan_tasks set step_wait = 'agent' where task = 'a'`:                           "plan_tasks_step_wait_since_check",
		`update plan_tasks set step_wait_since = now() where task = 'a'`:                       "plan_tasks_step_wait_since_check",
	} {
		if err := exec(sql); !refusedBy(err, "23514", constraint) {
			t.Errorf("%s = %v, want the check %s to refuse it (23514)", sql, err, constraint)
		}
	}
	if err := exec(`update plan_tasks set step_wait = 'agent', step_wait_since = '2026-11-30 06:00:00+00',
		start_reason = 'the reviewer sent the work back' where task = 'a'`); err != nil {
		t.Fatalf("task a's step waits for its agent: %v", err)
	}

	wayBack := wayBackOf(t, stepWaitVersion, stepWaitRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	for _, column := range []string{"step_wait", "step_wait_since", "start_reason"} {
		if err := exec(`update plan_tasks set ` + column + ` = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("a write of plan_tasks.%s after the way back = %v, want the column gone", column, err)
		}
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261204000200`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	if err := exec(releaseBeforesTask, "e"); err != nil {
		t.Fatalf("the release before's write of task e after the way back = %v, want it written", err)
	}
	standsAfter := append(slices.Clone(standsBefore), "d running at step 1, pass 0, hold ''", "e running at step 1, pass 0, hold ''")
	if got := rowsAsText(t, st, stepWaitStands); !slices.Equal(got, standsAfter) {
		t.Fatalf("the tasks after the way back stand %v, want %v, where they stood", got, standsAfter)
	}

	migrateThrough(t, st, stepRunsVersion-1)
	if got, want := rowsAsText(t, st, stepWaitWaits), append(slices.Clone(noWait), "e waits for '' since no moment, started for ''"); !slices.Equal(got, want) {
		t.Fatalf("the steps after the roll forward = %v, want %v", got, want)
	}

	// Drop this migration's columns again, then plan_tasks by plain SQL, and rerun the block.
	// This checks the missing-table case without running the plan-tables way back.
	if err := exec(wayBack); err != nil {
		t.Fatalf("run the way back to drop the columns again: %v", err)
	}
	if err := exec(`drop table plan_tasks cascade`); err != nil {
		t.Fatalf("drop plan_tasks as the way back of 20261117034837 does: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back once plan_tasks is gone: %v, want each statement to run with no error", err)
	}
}
