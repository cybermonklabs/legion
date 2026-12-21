package store

import (
	"slices"
	"testing"
	"time"
)

func TestThePlanTaskAttestsWayBackWaitsForThePlanToDrain(t *testing.T) {
	t.Parallel()
	type planRows struct {
		generation, version, givenSecondsLater int
		a, b, integration                      string
		attests                                bool
	}
	const (
		applies = iota
		finish
		giveAtZero
		giveAtCurrent
	)
	waitingAtZero := planRows{0, 1, 0, "waiting", "waiting", "waiting", true}
	waitingCopy := planRows{1, 1, 0, "waiting", "waiting", "waiting", true}
	doneCopy := planRows{1, 1, 0, "done", "done", "done", true}
	for _, tc := range []struct {
		name, phase       string
		generation, drain int
		regive            bool
		plans             []planRows
	}{
		{"running integration", "testing", 1, finish, false, []planRows{{1, 1, 0, "done", "done", "running", true}}},
		{"done integration beside a waiting task", "testing", 1, finish, false, []planRows{{1, 1, 0, "done", "waiting", "done", true}}},
		{"plan registered before the issue", "", 0, giveAtZero, false, []planRows{waitingAtZero}},
		{"generation zero plan before the recorded issue takes its first step", "admitted", 1, giveAtCurrent, false, []planRows{waitingAtZero}},
		{"drained plan carried from generation zero", "testing", 1, applies, false, []planRows{waitingAtZero, doneCopy}},
		{"drained plan carried on orphan readmission", "testing", 2, applies, false, []planRows{
			{1, 1, 0, "done", "done", "running", true}, {2, 1, 0, "done", "done", "done", true},
		}},
		{"newer plan at the issue generation supersedes generation zero", "admitted", 1, applies, false, []planRows{
			waitingAtZero, {1, 2, 1, "waiting", "waiting", "waiting", false},
		}},
		{"newer plan at the issue generation still has a list", "admitted", 1, finish, false, []planRows{
			waitingAtZero, {1, 2, 1, "waiting", "waiting", "waiting", true},
		}},
		{"drained copy given again", "testing", 1, applies, true, []planRows{waitingAtZero, doneCopy}},
		{"unfinished copy given again", "testing", 1, finish, true, []planRows{waitingAtZero, waitingCopy}},
		{"parked child's newer generation zero plan beside an older carry", "done", 1, giveAtZero, false, []planRows{
			{generation: 0, version: 1}, {0, 2, 1, "waiting", "waiting", "waiting", true}, doneCopy,
		}},
		{"first step can take a plan from a generation the issue left", "admitted", 2, giveAtCurrent, false, []planRows{doneCopy}},
		{"current plan displaces the earlier generation's plan", "admitted", 2, applies, false, []planRows{
			doneCopy, {2, 2, 1, "waiting", "waiting", "waiting", false},
		}},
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
			const issue = "LEGION-208"
			tree, status, giver := issue, "in_progress", "legion-legion-legion-208-architect"
			if tc.phase == "done" {
				tree, status, giver = "LEGION-207", "backlog", "legion-legion-legion-207-architect"
			}
			if tc.generation != 0 {
				exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
					values ($1, $2, 'LEGION', 'Test the integration', $3, $4, $5, 'A', 1)`,
					issue, tree, tc.phase, tc.generation, status)
			}
			var givenAt time.Time
			if err := st.Pool().QueryRow(t.Context(), `select now()`).Scan(&givenAt); err != nil {
				t.Fatal(err)
			}
			give := func(p planRows) {
				t.Helper()
				exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
					values ($1, $2, $3, 'owner', 'integration-plan', $4, $5)`,
					issue, p.generation, p.version, giver,
					givenAt.Add(time.Duration(p.givenSecondsLater)*time.Second))
				if p.integration == "" {
					return
				}
				kind, position := "", 0
				if p.integration == "running" || p.integration == "done" {
					kind, position = "step", 1
				}
				exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, attests, state, running_kind, position) values
					($1, $2, 'a', $3, 'Build A.', '{}', null, $4, '', 0),
					($1, $2, 'b', $3, 'Build B.', '{}', null, $5, '', 0),
					($1, $2, 'integration', $3, 'Test A with B.', '{a,b}', case when $6 then '{a}'::text[] end, $7, $8, $9)
					on conflict (issue, generation, task) do update set
						plan_version = excluded.plan_version, attests = excluded.attests`,
					issue, p.generation, p.version, p.a, p.b, p.attests, p.integration, kind, position)
				exec(`insert into plan_steps (issue, generation, task, position, role, type) values
					($1, $2, 'a', 1, 'implementer', 'implementation'),
					($1, $2, 'b', 1, 'implementer', 'implementation'),
					($1, $2, 'b', 2, 'tester', 'testing'),
					($1, $2, 'integration', 1, 'tester', 'testing')
					on conflict (issue, generation, task, position) do nothing`, issue, p.generation)
			}
			var wantSelection, wantAfter []string
			for _, p := range tc.plans {
				give(p)
				if p.integration != "" {
					selection := "NULL"
					if p.attests {
						selection = "{a}"
					}
					wantSelection = append(wantSelection, selection)
					wantAfter = append(wantAfter, "NULL")
				}
			}
			if tc.regive {
				exec(`update issue_plans set earlier_givers = earlier_givers || given_by, given_by = $3, given_at = $4
					where issue = $1 and generation = $2 and version = 1`,
					issue, tc.generation, "legion-legion-legion-208-sub-owner", givenAt.Add(time.Second))
			}
			const cols = `select column_name from information_schema.columns where table_schema = current_schema()
				and table_name = 'plan_tasks' and column_name = 'attests'`
			const selection = `select coalesce(attests::text, 'NULL') from plan_tasks where task = 'integration' order by generation`
			if got := rowsAsText(t, st, selection); !slices.Equal(got, wantSelection) {
				t.Fatalf("the integration tasks before rollback select %q, want %q", got, wantSelection)
			}
			back := wayBackOf(t, planTaskAttestsVersion, "the release that stores explicit attests")
			if tc.drain != applies {
				const tasks = `select to_jsonb(t)::text from plan_tasks t order by generation, task`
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
				switch tc.drain {
				case finish:
					exec(`update plan_tasks set state = 'done' where issue = $1 and generation = $2`, issue, tc.generation)
				case giveAtZero:
					give(planRows{0, 3, 2, "waiting", "waiting", "waiting", false})
				case giveAtCurrent:
					give(planRows{tc.generation, 3, 2, "waiting", "waiting", "waiting", false})
					wantAfter = append(wantAfter, "NULL")
				}
			}
			if err := runWayBack(t, st, back); err != nil {
				t.Fatalf("the way back with no blocking plan: %v", err)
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
