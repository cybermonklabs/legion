package workflowstore

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// A connection keeps the plan of a statement that it sent while an issue had one run, and no table here has
// statistics, so neither plan knows how many runs, launches and reports the issue has now. Four tables and
// the list of an import give a run one row each, and a plan may hand a row on through a bitmap, a sort or a group.
func TestTheReadOfAnIssuesRunsGrowsWithTheirNumberAndNoFaster(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	const issue = "LEG-1"
	seedIssues(t, pool, "LEG", seededIssue{issue, "in_progress", nil})
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"workflow_task_slots", "workflow_task_attempts", "workflow_run_launches", "workflow_run_reports",
		"workflow_task_imports", "workflow_task_import_continuations", "events"} {
		exec("alter table " + table + " set (autovacuum_enabled = false)")
	}
	exec(`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, 'default/default', 'default')`, issue)
	exec(`insert into workflow_task_imports (issue_key, import_id, contents) values ($1, gen_random_uuid(), '{"attempts": []}')`, issue)
	accepted, cut := minute(6), minute(30)
	seedRunsUpTo := func(runs int) {
		t.Helper()
		exec(`insert into workflow_task_attempts
				(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			select $1, gen_random_uuid(), 'default/default', 'default', gen_random_uuid(), 'LEG', '', 0, '{"id": "default", "role": "implementer"}', $2
			from generate_series((select count(*) from workflow_task_attempts where issue_key = $1) + 1, $3::int)`, issue, minute(1), runs)
		exec(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
			select issue_key, id, 1, id::text, 'task', 0, 1, 'session-' || id, gen_random_uuid(), $2 from workflow_task_attempts a
			where issue_key = $1 and not exists (select 1 from workflow_run_launches l where l.issue_key = a.issue_key and l.run_id = a.id)`, issue, minute(5))
		exec(`with reports as (
				insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision)
				select gen_random_uuid(), issue_key, run_id, 1, 'The work.', $2, '', '{}', $2 from workflow_run_launches l
				where issue_key = $1 and not exists (select 1 from workflow_run_reports r where r.issue_key = l.issue_key and r.run_id = l.run_id)
				returning id, run_id
			)
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select $1, (select coalesce(max(seq), 0) from events where issue_key = $1) + row_number() over (), $3,
				'{"kind": "user", "id": "alice"}', jsonb_build_object('receipt', id::text, 'run', run_id::text), false, $4
			from reports`, issue, string(report.TaskPass), report.Event, accepted)
		exec(`update workflow_task_imports set imported_at = $2::timestamptz + interval '1 hour', contents = jsonb_build_object('attempts',
				(select jsonb_agg(jsonb_build_object('id', gen_random_uuid())) from generate_series(1, $3::int)))
			where issue_key = $1`, issue, cut, runs)
	}
	connection, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	explained := map[string]func(pgx.Tx, explaintest.Statement) json.RawMessage{
		"a plan made now": func(tx pgx.Tx, statement explaintest.Statement) json.RawMessage {
			return explaintest.ExplainEach(t, ctx, tx, []explaintest.Statement{statement}, "force_custom_plan")[0]
		},
		"the plan kept from one run": func(tx pgx.Tx, statement explaintest.Statement) json.RawMessage {
			return explaintest.ExplainKept(t, ctx, tx, statement)
		},
	}
	moments := map[string]*time.Time{"now": nil, "at a past time": &cut}
	type read struct{ moment, plan string }
	handled := func(runs int) map[read]float64 {
		t.Helper()
		seedRunsUpTo(runs)
		rows := map[read]float64{}
		for moment, at := range moments {
			tx, err := connection.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_generic_plan`); err != nil {
				t.Fatal(err)
			}
			q := &explaintest.RecordedTx{Tx: tx}
			listed, err := IssueNativeRuns(ctx, q, issue, "LEG", at, nil, func(string) bool { return true })
			if err != nil {
				t.Fatal(err)
			}
			if len(listed) != runs || listed[0].EndedAt == nil || !listed[0].EndedAt.Equal(accepted) {
				t.Fatalf("%s the issue has %d runs, want %d that end at their reports' acceptance", moment, len(listed), runs)
			}
			for plan, explain := range explained {
				for _, statement := range q.Sent {
					rows[read{moment, plan}] += explaintest.RowsHandled(explaintest.Nodes(t, explain(tx, statement)))
				}
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return rows
	}
	handled(1)
	const rowsOfARun = 20
	for _, runs := range []int{200, 800} {
		for of, rows := range handled(runs) {
			t.Logf("%s, by %s: %.0f rows for %d runs", of.moment, of.plan, rows, runs)
			if rows > float64(rowsOfARun*runs) {
				t.Errorf("%s, by %s, the read handles %.0f rows for %d runs, want at most %d a run", of.moment, of.plan, rows, runs, rowsOfARun)
			}
		}
	}
}
