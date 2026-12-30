package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const joinReportsVersion = 20261203095600

const joinReportsRelease = "the release that keeps the reports of the steps that run together"

const planTaskBelow = `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, pass)
	values ('LEGION-208', 1, $1, 1, 'Test and review the widget.', 'running', 'step', $2, 0)`

const planTasksStand = `select task || ' ' || state || ' ' || running_kind || ' ' || position::text
	from plan_tasks where issue = 'LEGION-208' order by task`

const planTasksJoin = `select task || ' reported ' || join_reported::text || ' returns to ' || join_return_to::text
	from plan_tasks where issue = 'LEGION-208' order by task`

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
	restorePositionalStorage(t, st)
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
	restorePositionalStorage(t, st)
	if got, want := rowsAsText(t, st, planTasksJoin), append(slices.Clone(none), "c reported {} returns to 0"); !slices.Equal(got, want) {
		t.Fatalf("the tasks after the roll forward read %v, want %v: the way back drops what the release before neither writes nor reads", got, want)
	}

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
