package store

import (
	"slices"
	"testing"
)

func TestThePlanTaskAttestsWayBackWaitsForThePlanToDrain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state, kind, bState string
		generation, position      int
	}{
		{"running integration", "running", "step", "done", 1, 1},
		{"done integration beside a waiting task", "done", "step", "waiting", 1, 1},
		{"plan registered before the issue", "waiting", "", "waiting", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := emptyStore(t)
			migrateThrough(t, st, planTaskAttestsVersion)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := st.Pool().Exec(t.Context(), sql, args...); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			if tc.generation != 0 {
				exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
					values ('LEGION-208', 'LEGION-208', 'LEGION', 'Test the integration', 'testing', 1, 'in_progress', 'A', 1)`)
			}
			exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ('LEGION-208', $1, 1, 'owner', 'integration-plan', 'legion-legion-legion-208-architect', now())`, tc.generation)
			exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, attests, state, running_kind, position) values
				('LEGION-208', $1, 'a', 1, 'Build A.', '{}', null, case when $1::bigint = 0 then 'waiting' else 'done' end, '', 0),
				('LEGION-208', $1, 'b', 1, 'Build B.', '{}', null, $2, '', 0),
				('LEGION-208', $1, 'integration', 1, 'Test A with B.', '{a,b}', '{a}', $3, $4, $5)`,
				tc.generation, tc.bState, tc.state, tc.kind, tc.position)
			exec(`insert into plan_steps (issue, generation, task, position, role, type) values
				('LEGION-208', $1, 'a', 1, 'implementer', 'implementation'),
				('LEGION-208', $1, 'b', 1, 'implementer', 'implementation'),
				('LEGION-208', $1, 'b', 2, 'tester', 'testing'),
				('LEGION-208', $1, 'integration', 1, 'tester', 'testing')`, tc.generation)
			const cols = `select column_name from information_schema.columns where table_schema = current_schema()
				and table_name = 'plan_tasks' and column_name = 'attests'`
			const selection = `select coalesce(attests::text, 'NULL') from plan_tasks where task = 'integration'`
			const tasks = `select to_jsonb(t)::text from plan_tasks t order by task`
			if got := rowsAsText(t, st, selection); !slices.Equal(got, []string{"{a}"}) {
				t.Fatalf("the integration task before rollback selects %q, want {a}", got)
			}
			before := rowsAsText(t, st, tasks)
			back := wayBackOf(t, planTaskAttestsVersion, "the release that stores explicit attests")
			const refusal = "ERROR: finish or cancel plans with explicit attests and stop new attests registrations before rollback (SQLSTATE P0001)"
			if err := runWayBack(t, st, back); err == nil || err.Error() != refusal {
				t.Fatalf("the way back returned %v, want %q; attests columns after the attempt = %q, version rows = %d",
					err, refusal, rowsAsText(t, st, cols), timesRecorded(t, st, planTaskAttestsVersion))
			}
			if got := rowsAsText(t, st, tasks); !slices.Equal(got, before) {
				t.Fatalf("the refused way back changed plan tasks: got %q, want %q", got, before)
			}
			if got := timesRecorded(t, st, planTaskAttestsVersion); got != 1 {
				t.Fatalf("version rows after refusal = %d, want one", got)
			}

			if tc.generation == 0 {
				exec(`update plan_tasks set attests = null where task = 'integration'`)
			} else {
				exec(`update plan_tasks set state = 'done'`)
			}
			if err := runWayBack(t, st, back); err != nil {
				t.Fatalf("the way back after draining the plan: %v", err)
			}
			if got := rowsAsText(t, st, cols); len(got) != 0 {
				t.Fatalf("attests columns after the way back = %q, want none", got)
			}
			if got := timesRecorded(t, st, planTaskAttestsVersion); got != 0 {
				t.Fatalf("version rows after the way back = %d, want none", got)
			}
			if got := migrateThrough(t, st, planTaskAttestsVersion); got != 1 {
				t.Fatalf("the roll forward applied %d migrations, want this one again", got)
			}
			if got := rowsAsText(t, st, selection); !slices.Equal(got, []string{"NULL"}) {
				t.Fatalf("the integration task after rolling forward selects %q, want NULL", got)
			}
		})
	}
}
