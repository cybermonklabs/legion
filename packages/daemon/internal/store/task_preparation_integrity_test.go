package store

import (
	_ "embed"
	"strings"
	"testing"
)

//go:embed task_preparation_precheck.sql
var taskPreparationPrecheck string

func TestTaskPreparationUpgradeStopsForUnstartedPullRequestReaders(t *testing.T) {
	t.Parallel()
	const version = taskPreparationRemovedVersion
	for _, tc := range []struct {
		name       string
		phase      string
		task       string
		gen        int
		role       string
		prep       bool
		began      bool
		join       bool
		pull       string
		headLength int
		used       bool
		multi      bool
		refuse     bool
	}{
		{name: "clean database"},
		{name: "waiting reviewer", phase: "admitted", task: "review", gen: 1, role: "reviewer", refuse: true},
		{name: "waiting tester", phase: "admitted", task: "test", gen: 1, role: "tester", refuse: true},
		{name: "held owner acceptance", phase: "held", task: "accept", gen: 1, role: "acceptance", refuse: true},
		{name: "registered before admission", task: "review", gen: 0, role: "reviewer", refuse: true},
		{name: "prepared plan", phase: "admitted", task: "review", gen: 1, role: "reviewer", prep: true},
		{name: "custom pass or fail step with one input and no merge", phase: "admitted", task: "check", gen: 1, role: "checker", used: true},
		{name: "custom pass or fail step that merges the issue", phase: "admitted", task: "check", gen: 1, role: "checker", refuse: true},
		{name: "custom pass or fail step that reads two inputs", phase: "admitted", task: "check", gen: 1, role: "checker", used: true, multi: true, refuse: true},
		{name: "reviewer already started", phase: "reviewing", task: "review", gen: 1, role: "reviewer", began: true},
		{name: "reviewer saved restart has no pull request", phase: "reviewing", task: "review", gen: 1, role: "reviewer", began: true, join: true, refuse: true},
		{name: "reviewer saved restart has a closed pull request", phase: "reviewing", task: "review", gen: 1, role: "reviewer", began: true, join: true, pull: "closed", refuse: true},
		{name: "reviewer saved restart has an open pull request", phase: "reviewing", task: "review", gen: 1, role: "reviewer", began: true, join: true, pull: "open"},
		{name: "reviewer saved restart has an open pull request with a 64-digit head", phase: "reviewing", task: "review", gen: 1, role: "reviewer", began: true, join: true, pull: "open", headLength: 64},
		{name: "reviewer saved restart has an open pull request with a malformed head", phase: "reviewing", task: "review", gen: 1, role: "reviewer", began: true, join: true, pull: "open", headLength: 63, refuse: true},
		{name: "finished issue", phase: "done", task: "review", gen: 1, role: "reviewer"},
		{name: "historical generation", phase: "admitted", task: "review", gen: 2, role: "reviewer"},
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
			if tc.phase != "" {
				status := "in_progress"
				if tc.phase == "done" {
					status = "done"
				}
				issueGen := tc.gen
				if tc.name == "historical generation" {
					issueGen++
				}
				exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
					values ($1, $1, 'LEGION', 'A branch to prepare', $2, $3, $4, 'A', 1)`, key, tc.phase, issueGen, status)
			}
			if tc.task != "" {
				exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
					values ($1, $2, 4, 'owner', 'plan-doc', 'architect', now())`, key, tc.gen)
				state, kind, place := "waiting", "", 0
				if tc.began {
					state, kind, place = "running", "step", 1
				} else if tc.phase == "held" {
					state = "held"
				}
				needs := []string{"input"}
				if tc.multi {
					needs = append(needs, "second")
				}
				exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position)
					values ($1, $2, $3, 4, 'Read the input changes.', $4, $5, $6, $7)`, key, tc.gen, tc.task, needs, state, kind, place)
				if tc.used {
					exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state)
						values ($1, $2, 'merge', 4, 'Prepare and merge the changes.', array[$3::text], 'waiting')`, key, tc.gen, tc.task)
					exec(`insert into plan_steps (issue, generation, task, position, role, type)
						values ($1, $2, 'merge', 1, 'implementer', 'implementation')`, key, tc.gen)
				}
				readerAt := 1
				if tc.prep {
					exec(`insert into plan_steps (issue, generation, task, position, role, type)
						values ($1, $2, $3, 1, 'implementer', 'implementation')`, key, tc.gen, tc.task)
					readerAt = 2
				}
				readerType := map[string]string{"tester": "testing", "reviewer": "review", "acceptance": "acceptance", "checker": "testing"}[tc.role]
				exec(`insert into plan_steps (issue, generation, task, position, role, type)
					values ($1, $2, $3, $4, $5, $6)`, key, tc.gen, tc.task, readerAt, tc.role, readerType)
				if tc.began {
					exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, branch, role)
						values ($1, $2, $3, 'step', 1, 1, 'legion-legion-legion-208-reviewer', now(), 'open', 1, 'legion/LEGION-208', 'reviewer')`, key, tc.gen, tc.task)
				}
				if tc.join {
					exec(`update plan_tasks set branch = 'legion/LEGION-208.review', step_wait = 'join', step_wait_since = now(), join_attempt = 2
						where issue = $1 and generation = $2 and task = $3`, key, tc.gen, tc.task)
				}
				if tc.pull != "" {
					headLength := tc.headLength
					if headLength == 0 {
						headLength = 40
					}
					exec(`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts,
						blocked_attempts, check_runs, generation, snapshot, head_counted, state) values
						($1, 'acme/widgets', 12, 'legion/LEGION-208.review', repeat('a', $4), now(), '[]', 0, 0, '[]', $2, '', '', $3)`,
						key, tc.gen, tc.pull, headLength)
				}
			}
			var name string
			var count int
			if err := st.Pool().QueryRow(ctx, taskPreparationPrecheck).Scan(&name, &count); err != nil {
				t.Fatalf("run the operator's precheck: %v", err)
			}
			want := 0
			if tc.refuse {
				want = 1
			}
			if name != "pull request preparation required" || count != want {
				t.Errorf("operator's precheck = %q, %d tasks; want the preparation check to count %d", name, count, want)
			}
			applied, err := st.pool.pg.Migrate(ctx, migrationsThrough(t, version))
			if !tc.refuse {
				if err != nil || applied != 1 {
					t.Fatalf("upgrade applied %d migrations, error %v; want its task-preparation migration to commit", applied, err)
				}
				return
			}
			if err == nil || applied != 0 || !strings.Contains(err.Error(), "pull request preparation required") ||
				!strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), tc.task) {
				t.Fatalf("upgrade applied %d migrations, error %v; want a preparation stop naming %s task %s", applied, err, key, tc.task)
			}
			var recorded bool
			if err := st.Pool().QueryRow(ctx, `select exists(select 1 from schema_version where version = $1)`, version).Scan(&recorded); err != nil || recorded {
				t.Fatalf("the refused upgrade recorded its version: %t, error %v", recorded, err)
			}
		})
	}
}
