package store

import (
	"slices"
	"testing"
)

func TestTaskPreparationUpgradeKeepsEveryPlanTaskWithNoImplementer(t *testing.T) {
	t.Parallel()
	const version = taskPreparationRemovedVersion
	for _, tc := range []struct {
		name, phase, task, role  string
		began, join, used, multi bool
	}{
		{name: "waiting reviewer", phase: "admitted", task: "review", role: "reviewer"},
		{name: "custom pass or fail step that merges the issue", phase: "admitted", task: "check", role: "checker"},
		{name: "custom pass or fail step that reads two inputs", phase: "admitted", task: "check", role: "checker", used: true, multi: true},
		{name: "reviewer saved restart has no pull request", phase: "reviewing", task: "review", role: "reviewer", began: true, join: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := emptyStore(t)
			migrateThrough(t, st, version-1)
			const key = "LEGION-208"
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, $1, 'LEGION', 'A branch to prepare', $2, 1, 'in_progress', 'A', 1)`, key, tc.phase)
			exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ($1, 1, 4, 'owner', 'plan-doc', 'architect', now())`, key)
			state, kind, place := "waiting", "", 0
			if tc.began {
				state, kind, place = "running", "step", 1
			}
			needs := []string{"input"}
			if tc.multi {
				needs = append(needs, "second")
			}
			exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position)
				values ($1, 1, $2, 4, 'Read the input changes.', $3, $4, $5, $6)`, key, tc.task, needs, state, kind, place)
			if tc.used {
				exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state)
					values ($1, 1, 'merge', 4, 'Prepare and merge the changes.', array[$2::text], 'waiting')`, key, tc.task)
				exec(`insert into plan_steps (issue, generation, task, position, role, type)
					values ($1, 1, 'merge', 1, 'implementer', 'implementation')`, key)
			}
			readerType := map[string]string{"reviewer": "review", "checker": "testing"}[tc.role]
			exec(`insert into plan_steps (issue, generation, task, position, role, type)
				values ($1, 1, $2, 1, $3, $4)`, key, tc.task, tc.role, readerType)
			if tc.began {
				exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, branch, role)
					values ($1, 1, $2, 'step', 1, 1, 'legion-legion-legion-208-reviewer', now(), 'open', 1, 'legion/LEGION-208', 'reviewer')`, key, tc.task)
			}
			if tc.join {
				exec(`update plan_tasks set branch = 'legion/LEGION-208.review', step_wait = 'join', step_wait_since = now(), join_attempt = 2
					where issue = $1 and generation = 1 and task = $2`, key, tc.task)
			}
			const tasks = `select row(task, state, running_kind, position, step_wait)::text from plan_tasks where issue = 'LEGION-208' order by generation, task`
			before := rowsAsText(t, st, tasks)
			applied, err := st.pool.pg.Migrate(ctx, migrationsThrough(t, version))
			if err != nil || applied != 1 {
				t.Fatalf("upgrade applied %d migrations, error %v; want its task-preparation migration to commit", applied, err)
			}
			if after := rowsAsText(t, st, tasks); !slices.Equal(after, before) {
				t.Fatalf("the upgrade changed the plan's tasks from %v to %v, want each kept as it was", before, after)
			}
		})
	}
}
