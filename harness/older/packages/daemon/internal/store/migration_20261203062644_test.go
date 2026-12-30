package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const planStepTogetherVersion = 20261203062644

const planStepTogetherRelease = "the release that runs the steps a plan joins with + together"

var planStepsBelow = []string{
	`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
	values ('LEGION-208', 1, $1, 1, 'tester', 'testing', '', 'tester')`,
	`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
	values ('LEGION-208', 1, $1, 2, 'reviewer', 'review', '', 'reviewer')`,
}

const planStepsStand = `select task || ' ' || position::text || ' ' || role || ' ' || type || ' ' || quote_literal(agent)
	from plan_steps where issue = 'LEGION-208' order by task, position`

const planStepsJoined = `select task || ' ' || position::text || ' together ' || together::text
	from plan_steps where issue = 'LEGION-208' order by task, position`

func TestMigrationPlanStepTogether(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, planStepTogetherVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	writeBelow := func(task string) error {
		if err := exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, pass)
			values ('LEGION-208', 1, $1, 1, 'Test and review the widget.', 'waiting', '', 0, 0)`, task); err != nil {
			return err
		}
		for _, statement := range planStepsBelow {
			if err := exec(statement, task); err != nil {
				return err
			}
		}
		return nil
	}
	if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatalf("record the plan of LEGION-208 before the migration: %v", err)
	}
	if err := exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, pass)
		values ('LEGION-208', 1, 'a', 1, 'Build the widget.', 'running', 'step', 3, 0)`); err != nil {
		t.Fatalf("record task a of LEGION-208 before the migration: %v", err)
	}
	for at, step := range []struct{ role, typ, key string }{
		{"planner", "planning", ""}, {"implementer", "implementation", ""}, {"tester", "testing", ""}, {"reviewer", "review", ""},
		{"acceptance", "review", "owner"},
	} {
		if err := exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key)
			values ('LEGION-208', 1, 'a', $1, $2, $3, $4)`, at+1, step.role, step.typ, step.key); err != nil {
			t.Fatalf("record step %d of task a before the migration: %v", at+1, err)
		}
	}
	if err := exec(`update plan_steps set together = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of plan_steps.together before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}
	standsBefore := rowsAsText(t, st, planStepsStand)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the mark of a step that runs together: %v", err)
	}
	restorePositionalStorage(t, st)
	if got := rowsAsText(t, st, planStepsStand); !slices.Equal(got, standsBefore) {
		t.Fatalf("the steps after the migration stand %v, want %v, where they stood", got, standsBefore)
	}
	if err := writeBelow("b"); err != nil {
		t.Fatalf("the write of task b's steps in the columns below the migration, after it = %v, want them written: a write that names no mark still lands", err)
	}
	notJoined := []string{"a 1 together false", "a 2 together false", "a 3 together false", "a 4 together false", "a 5 together false",
		"b 1 together false", "b 2 together false"}
	if got := rowsAsText(t, st, planStepsJoined); !slices.Equal(got, notJoined) {
		t.Fatalf("the steps after the migration read %v, want %v: no release before this one joined steps", got, notJoined)
	}
	if err := exec(`update plan_steps set together = true where issue = 'LEGION-208' and task = 'a' and position = 1`); err == nil ||
		!strings.Contains(err.Error(), "plan_steps_together_check") {
		t.Fatalf("a mark on the first step of task a = %v, want the refusal of plan_steps_together_check", err)
	}
	if err := exec(`update plan_steps set together = true where issue = 'LEGION-208' and task = 'a' and position = 4`); err != nil {
		t.Fatalf("the reviewer's step of task a runs together with the tester's: %v", err)
	}
	if got := rowsAsText(t, st, planStepsJoined); !slices.Contains(got, "a 4 together true") {
		t.Fatalf("the steps after the reviewer's mark read %v, want a 4 joined", got)
	}
	standsJoined := rowsAsText(t, st, planStepsStand)

	wayBack := wayBackOf(t, planStepTogetherVersion, planStepTogetherRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	if err := exec(`update plan_steps set together = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of plan_steps.together after the way back = %v, want the column gone", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from pg_constraint where conname = 'plan_steps_together_check'`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the checks named plan_steps_together_check after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261203062644`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, st, planStepsStand); !slices.Equal(got, standsJoined) {
		t.Fatalf("the steps after the way back stand %v, want %v, where they stood", got, standsJoined)
	}
	if err := writeBelow("c"); err != nil {
		t.Fatalf("the write of task c's steps in the columns below the migration, after the way back = %v, want them written", err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate again after the way back: %v", err)
	}
	restorePositionalStorage(t, st)
	if got, want := rowsAsText(t, st, planStepsJoined), append(slices.Clone(notJoined), "c 1 together false", "c 2 together false"); !slices.Equal(got, want) {
		t.Fatalf("the steps after the roll forward read %v, want %v: the way back drops what the release before neither writes nor reads", got, want)
	}

	if err := exec(wayBack); err != nil {
		t.Fatalf("run the way back to drop the column again: %v", err)
	}
	if err := exec(`drop table plan_steps cascade`); err != nil {
		t.Fatalf("drop plan_steps as the way back of 20261117034837 does: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back once plan_steps is gone: %v, want each statement to run with no error", err)
	}
}
