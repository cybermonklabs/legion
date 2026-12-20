package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// joinReturnTargetsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const joinReturnTargetsVersion = 20261220023658

// joinReturnTargetsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const joinReturnTargetsRelease = "the release that keeps each joined report's own return target"

// planTasksTargets is what each task of the plan keeps of the reports of the join at its place, as
// text in task order: the places whose report the join took, the earliest step a failed one named,
// and the step each named.
const planTasksTargets = `select task || ' reported ' || join_reported::text || ' returns to ' || join_return_to::text ||
	' targets ' || join_return_targets::text from plan_tasks where issue = 'LEGION-208' order by task`

// 20261220023658 adds plan_tasks.join_return_targets, the step each report a join took named to
// return to, in the order of join_reported (record.PlanTask.JoinReturnTargets). The database is
// migrated through every version below this one, with task a written by plain SQL in the columns
// those versions hold, at its tester's step 3 with the join's report of step 3 taken and step 2 to
// return to: the column is unknown before the migration, which is what shows the fixture is the
// shape below it. The task the migration finds keeps its state, its place, its taken report and its
// earliest target, and reads as keeping no target of each report. A task written in the columns
// below the migration (the release before's writes, which do not name the column) is still written
// after it. The check refuses a target below 0. The way back the migration's header gives, run after
// task a kept each report's target, drops the column with its check and deletes the version row,
// leaves the join's reports and its earliest target as they stood, and the same write of a task
// lands after it. Migrate then adds the column again, with no target kept. The way back runs again
// with no error: where the column is gone, and where plan_tasks is gone.
//
// The fault it catches is a column added with no default, which a task the release before writes
// on a database the two releases share leaves null, so no read of the plan's tasks takes that row,
// and a way back that leaves the column standing.
func TestMigrationJoinReturnTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, joinReturnTargetsVersion-1)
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
	if err := exec(`update plan_tasks set join_reported = '{3}', join_return_to = 2 where issue = 'LEGION-208' and task = 'a'`); err != nil {
		t.Fatalf("task a keeps its tester's report and the step to return to before the migration: %v", err)
	}
	if err := exec(`update plan_tasks set join_return_targets = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of plan_tasks.join_return_targets before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}
	standsBefore := rowsAsText(t, st, planTasksStand)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through each joined report's return target: %v", err)
	}
	if got := rowsAsText(t, st, planTasksStand); !slices.Equal(got, standsBefore) {
		t.Fatalf("the tasks after the migration stand %v, want %v, where they stood", got, standsBefore)
	}
	if err := exec(planTaskBelow, "b", 1); err != nil {
		t.Fatalf("the write of task b in the columns below the migration, after it = %v, want it written: a write that does not name the column still lands", err)
	}
	none := []string{"a reported {3} returns to 2 targets {}", "b reported {} returns to 0 targets {}"}
	if got := rowsAsText(t, st, planTasksTargets); !slices.Equal(got, none) {
		t.Fatalf("the tasks after the migration read %v, want %v: the report taken before keeps its earliest target and names none of its own", got, none)
	}
	if err := exec(`update plan_tasks set join_return_targets = '{-1}' where issue = 'LEGION-208' and task = 'a'`); err == nil ||
		!strings.Contains(err.Error(), "plan_tasks_join_return_targets_check") {
		t.Fatalf("a target below 0 = %v, want the refusal of plan_tasks_join_return_targets_check", err)
	}
	if err := exec(`update plan_tasks set join_reported = '{3,4}', join_return_to = 1, join_return_targets = '{2,1}'
		where issue = 'LEGION-208' and task = 'a'`); err != nil {
		t.Fatalf("task a keeps each report's target: %v", err)
	}
	if got := rowsAsText(t, st, planTasksTargets); !slices.Contains(got, "a reported {3,4} returns to 1 targets {2,1}") {
		t.Fatalf("the tasks after task a's reports read %v, want a to keep step 3's target 2 and step 4's target 1", got)
	}
	standsReported := rowsAsText(t, st, planTasksStand)

	wayBack := wayBackOf(t, joinReturnTargetsVersion, joinReturnTargetsRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	if err := exec(`update plan_tasks set join_return_targets = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of plan_tasks.join_return_targets after the way back = %v, want the column gone", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from pg_constraint where conname = 'plan_tasks_join_return_targets_check'`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the checks named plan_tasks_join_return_targets_check after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261220023658`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, st, planTasksStand); !slices.Equal(got, standsReported) {
		t.Fatalf("the tasks after the way back stand %v, want %v, where they stood", got, standsReported)
	}
	if got := rowsAsText(t, st, planTasksJoin); !slices.Contains(got, "a reported {3,4} returns to 1") {
		t.Fatalf("the tasks after the way back read %v, want a's reports and earliest target as they stood", got)
	}
	if err := exec(planTaskBelow, "c", 1); err != nil {
		t.Fatalf("the write of task c in the columns below the migration, after the way back = %v, want it written", err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate again after the way back: %v", err)
	}
	if got := rowsAsText(t, st, planTasksTargets); !slices.Contains(got, "c reported {} returns to 0 targets {}") {
		t.Fatalf("the tasks after the roll forward read %v, want task c with no target kept", got)
	}

	// The way back of 20261117034837 drops plan_tasks, and a project's session after the first
	// runs this way back again once the table is gone.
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
