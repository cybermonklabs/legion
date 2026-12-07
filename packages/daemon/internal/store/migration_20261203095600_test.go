package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// joinReportsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const joinReportsVersion = 20261203095600

// joinReportsRelease names the release whose way back the migration's header carries, as a failure
// to read that block names it.
const joinReportsRelease = "the release that keeps the reports of the steps that run together"

// runTheJoinsWaysBack runs on conn, newest first, the ways back of the two migrations of the
// release that runs the steps a plan joins with + together: this one's, which drops
// plan_tasks.join_reported and join_return_to, then 20261203062644_plan_step_together's, which
// drops plan_steps.together. That release ships after every other migration's, so a rollback past
// it runs them before every other way back, whatever their versions (docs/kubernetes.md,
// docs/rollbacks/20261203095600_join_reports.md, docs/rollbacks/20261203062644_plan_step_together.md).
func runTheJoinsWaysBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	for _, wayBack := range []struct {
		version int
		release string
	}{
		{joinReportsVersion, joinReportsRelease},
		{planStepTogetherVersion, planStepTogetherRelease},
	} {
		if _, err := conn.run(t, wayBackOf(t, wayBack.version, wayBack.release), ""); err != nil {
			t.Fatalf("run the way back of %s, which runs before every other way back: %v", wayBack.release, err)
		}
	}
}

// planTaskBelow is the write of task $1 of LEGION-208's plan at generation 1 in the columns of
// plan_tasks the release before names and no other: a task running at its step $2.
const planTaskBelow = `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, pass)
	values ('LEGION-208', 1, $1, 1, 'Test and review the widget.', 'running', 'step', $2, 0)`

// planTasksStand is each task of LEGION-208, as text in task order, by the columns below this
// migration: its state and its place.
const planTasksStand = `select task || ' ' || state || ' ' || running_kind || ' ' || position::text
	from plan_tasks where issue = 'LEGION-208' order by task`

// planTasksJoin is what each task of LEGION-208 keeps of the reports of the join at its place, as
// text in task order: the places whose report the join took, and the step a failed report named.
const planTasksJoin = `select task || ' reported ' || join_reported::text || ' returns to ' || join_return_to::text
	from plan_tasks where issue = 'LEGION-208' order by task`

// 20261203095600 adds plan_tasks.join_reported and plan_tasks.join_return_to, what a task keeps of
// the reports of the steps that run together at its place (record.PlanTask.JoinReported and
// JoinReturnTo): the place of each step whose report the join has taken, and the earliest step a
// failed report named as the one the task returns to. The database is migrated through every
// version below this one, with task a written by plain SQL in the columns those versions hold,
// running at its tester's step 3: the two columns are unknown before the migration, which is what
// shows the fixture is the shape below it. No release before this one ran steps together, so the
// task the migration finds keeps its state and its place and reads as holding no report and no
// step to return to. A task written in the columns below the migration (the release before's
// writes, which name neither column) is still written after it, and reads the same. The check
// refuses a step below 0 to return to. The way back the migration's header gives, run after task a
// kept the tester's report and a step to return to, drops the two columns with the check and
// deletes the version row, leaves each task where it stood, and the same write of a task lands
// after it. Migrate then adds the columns again, with no report kept. The way back runs again with
// no error, as each project's session of a rollback runs it: where the columns are gone, and where
// plan_tasks is gone, which the way back of 20261117034837 drops.
//
// The fault it catches is a column added with no default, which a task the release before writes
// on a database the two releases share leaves null, so no read of the plan's tasks takes that row
// (its control: join_reported integer[] with no default, under which the read of the tasks after
// that write fails), and a way back that leaves a column standing.
func TestMigrationJoinReports(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, joinReportsVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatalf("record the plan of LEGION-208 before the migration: %v", err)
	}
	if err := exec(planTaskBelow, "a", 3); err != nil {
		t.Fatalf("record task a of LEGION-208 before the migration: %v", err)
	}
	for _, column := range []string{"join_reported", "join_return_to"} {
		if err := exec(`update plan_tasks set ` + column + ` = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("a write of plan_tasks.%s before the migration = %v, want the column unknown: the fixture is not the old shape", column, err)
		}
	}
	standsBefore := rowsAsText(t, st, planTasksStand)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the reports of the steps that run together: %v", err)
	}
	if got := rowsAsText(t, st, planTasksStand); !slices.Equal(got, standsBefore) {
		t.Fatalf("the tasks after the migration stand %v, want %v, where they stood", got, standsBefore)
	}
	if err := exec(planTaskBelow, "b", 1); err != nil {
		t.Fatalf("the write of task b in the columns below the migration, after it = %v, want it written: a write that names neither column still lands", err)
	}
	none := []string{"a reported {} returns to 0", "b reported {} returns to 0"}
	if got := rowsAsText(t, st, planTasksJoin); !slices.Equal(got, none) {
		t.Fatalf("the tasks after the migration read %v, want %v: no release before this one ran steps together", got, none)
	}
	if err := exec(`update plan_tasks set join_return_to = -1 where issue = 'LEGION-208' and task = 'a'`); err == nil ||
		!strings.Contains(err.Error(), "plan_tasks_join_return_to_check") {
		t.Fatalf("a step below 0 to return to = %v, want the refusal of plan_tasks_join_return_to_check", err)
	}
	if err := exec(`update plan_tasks set join_reported = '{3}', join_return_to = 2 where issue = 'LEGION-208' and task = 'a'`); err != nil {
		t.Fatalf("task a keeps its tester's report and the step to return to: %v", err)
	}
	if got := rowsAsText(t, st, planTasksJoin); !slices.Contains(got, "a reported {3} returns to 2") {
		t.Fatalf("the tasks after task a's report read %v, want a to keep step 3's report and step 2 to return to", got)
	}
	standsReported := rowsAsText(t, st, planTasksStand)

	wayBack := wayBackOf(t, joinReportsVersion, joinReportsRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	for _, column := range []string{"join_reported", "join_return_to"} {
		if err := exec(`update plan_tasks set ` + column + ` = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("a write of plan_tasks.%s after the way back = %v, want the column gone", column, err)
		}
	}
	if got := rowsAsText(t, st, `select count(*)::text from pg_constraint where conname = 'plan_tasks_join_return_to_check'`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the checks named plan_tasks_join_return_to_check after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261203095600`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, st, planTasksStand); !slices.Equal(got, standsReported) {
		t.Fatalf("the tasks after the way back stand %v, want %v, where they stood", got, standsReported)
	}
	if err := exec(planTaskBelow, "c", 1); err != nil {
		t.Fatalf("the write of task c in the columns below the migration, after the way back = %v, want it written", err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate again after the way back: %v", err)
	}
	if got, want := rowsAsText(t, st, planTasksJoin), append(slices.Clone(none), "c reported {} returns to 0"); !slices.Equal(got, want) {
		t.Fatalf("the tasks after the roll forward read %v, want %v: the way back drops what the release before neither writes nor reads", got, want)
	}

	// The way back of 20261117034837 drops plan_tasks, and a project's session after the first
	// runs this way back again once the table is gone.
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
