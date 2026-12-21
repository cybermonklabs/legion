package store

import (
	"slices"
	"testing"
)

func TestThePlanTaskAttestsWayBackWaitsForThePlanToDrain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state, kind, bState                 string
		planGeneration, issueGeneration, position int
		carried                                   bool
	}{
		{"running integration", "running", "step", "done", 1, 1, 1, false},
		{"done integration beside a waiting task", "done", "step", "waiting", 1, 1, 1, false},
		{"plan registered before the issue", "waiting", "", "waiting", 0, 0, 0, false},
		{"generation zero plan before the recorded issue takes its first step", "waiting", "", "waiting", 0, 1, 0, false},
		{"drained plan carried from generation zero", "waiting", "", "waiting", 0, 1, 0, true},
		{"drained plan carried on orphan readmission", "running", "step", "done", 1, 2, 1, true},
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
			if tc.issueGeneration != 0 {
				phase := "testing"
				if tc.planGeneration == 0 && !tc.carried {
					phase = "admitted"
				}
				exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
					values ('LEGION-208', 'LEGION-208', 'LEGION', 'Test the integration', $1, $2, 'in_progress', 'A', 1)`,
					phase, tc.issueGeneration)
			}
			exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ('LEGION-208', $1, 1, 'owner', 'integration-plan', 'legion-legion-legion-208-architect', now())`, tc.planGeneration)
			exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, attests, state, running_kind, position) values
				('LEGION-208', $1, 'a', 1, 'Build A.', '{}', null, case when $1::bigint = 0 then 'waiting' else 'done' end, '', 0),
				('LEGION-208', $1, 'b', 1, 'Build B.', '{}', null, $2, '', 0),
				('LEGION-208', $1, 'integration', 1, 'Test A with B.', '{a,b}', '{a}', $3, $4, $5)`,
				tc.planGeneration, tc.bState, tc.state, tc.kind, tc.position)
			exec(`insert into plan_steps (issue, generation, task, position, role, type) values
				('LEGION-208', $1, 'a', 1, 'implementer', 'implementation'),
				('LEGION-208', $1, 'b', 1, 'implementer', 'implementation'),
				('LEGION-208', $1, 'b', 2, 'tester', 'testing'),
				('LEGION-208', $1, 'integration', 1, 'tester', 'testing')`, tc.planGeneration)
			wantSelection, wantAfter := []string{"{a}"}, []string{"NULL"}
			if tc.carried {
				exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
					select issue, $2, version, source, artifact_id, given_by, given_at
					from issue_plans where issue = 'LEGION-208' and generation = $1`, tc.planGeneration, tc.issueGeneration)
				exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, attests, state, running_kind, position)
					select issue, $2, task, plan_version, block_text, needs, attests, 'done', running_kind, position
					from plan_tasks where issue = 'LEGION-208' and generation = $1`, tc.planGeneration, tc.issueGeneration)
				exec(`insert into plan_steps (issue, generation, task, position, role, type)
					select issue, $2, task, position, role, type
					from plan_steps where issue = 'LEGION-208' and generation = $1`, tc.planGeneration, tc.issueGeneration)
				wantSelection = append(wantSelection, "{a}")
				wantAfter = append(wantAfter, "NULL")
			}
			const cols = `select column_name from information_schema.columns where table_schema = current_schema()
				and table_name = 'plan_tasks' and column_name = 'attests'`
			const selection = `select coalesce(attests::text, 'NULL') from plan_tasks where task = 'integration' order by generation`
			if got := rowsAsText(t, st, selection); !slices.Equal(got, wantSelection) {
				t.Fatalf("the integration tasks before rollback select %q, want %q", got, wantSelection)
			}
			back := wayBackOf(t, planTaskAttestsVersion, "the release that stores explicit attests")
			if !tc.carried {
				const tasks = `select to_jsonb(t)::text from plan_tasks t order by task`
				before := rowsAsText(t, st, tasks)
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
				if tc.planGeneration == 0 {
					exec(`update plan_tasks set attests = null where task = 'integration'`)
				} else {
					exec(`update plan_tasks set state = 'done'`)
				}
			}
			if err := runWayBack(t, st, back); err != nil {
				t.Fatalf("the way back after draining the current plan: %v", err)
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
			if got := rowsAsText(t, st, selection); !slices.Equal(got, wantAfter) {
				t.Fatalf("the integration tasks after rolling forward select %q, want %q", got, wantAfter)
			}
		})
	}
}
