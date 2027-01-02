package workflowstore

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

const reportReceiptIndex = "events_workflow_report_receipt"

func TestReportReceiptReadsUseBothIndexKeys(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const migration = 20261231232218
	db := storetest.OpenWithout(t, migration)
	pool := db.Pool
	const issue = "LEG-1"
	const task = "default/default"
	accepted := minute(6)
	seedIssues(t, pool, "LEG", seededIssue{issue, "done", new(minute(10))})
	plan := putPlan(t, pool, defaultPlan(uuid.NewString(), issue, 1), minute(0))
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local statement_timeout = 0; set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `with written as (
				insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				select $1, n + 100, 'workflow.task.changed', '{"kind":"session","id":"worker"}', '{}', false, $2
				from generate_series(1, 200000) n
				returning id, created_at
			)
			insert into event_delivery_state (id, published_at) select id, created_at from written`, issue, minute(2))
		return err
	}); err != nil {
		t.Fatalf("seed the issue's unrelated events: %v", err)
	}
	exec(`with written as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, 200101, 'issue.updated', '{"kind":"user","id":"alice"}', '{"blocked_by":["LEG-2"]}', false, $2)
			returning id, created_at
		)
		insert into event_delivery_state (id, published_at) select id, created_at from written`, issue, minute(3))
	run := seedNativeRun(t, pool, issue, plan.ID, nativeRun{task: task, started: minute(1), launchEnded: minute(5),
		decision: report.TaskPass, accepted: &accepted})
	exec(`update workflow_task_slots set attempt = $3, merges = true where issue_key = $1 and task_key = $2`, issue, task, run)
	exec(`create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select true $$`)
	exec(`analyze events`)

	var receipt string
	if err := pool.QueryRow(ctx, `select id::text from workflow_run_reports where issue_key = $1 and run_id = $2`, issue, run).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	workflow := func(t *testing.T) *TaskWorkflow {
		t.Helper()
		w, err := readTaskWorkflowFacts(ctx, pool, issue)
		if err != nil {
			t.Fatal(err)
		}
		w.blockedBy = []string{"LEG-2"}
		return w
	}
	cases := []struct {
		name, alias string
		read        func(*testing.T, store.Queryer)
	}{
		{"task snapshot", "events", func(t *testing.T, q store.Queryer) {
			w := workflow(t)
			if err := w.ProjectNativeSteps(ctx, q, []MadePlan{{Plan: plan}}, nil); err != nil {
				t.Fatal(err)
			}
			if len(w.Attempts) != 1 || w.Attempts[0].Step == nil || w.Attempts[0].Step.EndedAt == nil || !w.Attempts[0].Step.EndedAt.Equal(accepted) {
				t.Fatalf("native step did not end at its acceptance: %+v", w.Attempts)
			}
		}},
		{"listed native steps", "events", func(t *testing.T, q store.Queryer) {
			times, err := readListedNativeStepReportTimes(ctx, q, map[string]nativeStepReceipt{receipt: {issue, run}})
			if err != nil || !times[receipt].Equal(accepted) {
				t.Fatalf("listed step acceptance = %v, %v, want %v", times, err, accepted)
			}
		}},
		{"project plans", "e", func(t *testing.T, q store.Queryer) {
			plans, err := ProjectPlans(ctx, q, "LEG", Window{}, PlansFilter{})
			if err != nil || len(plans.Issues) != 1 || plans.Issues[0].EndedAt == nil || !plans.Issues[0].EndedAt.Equal(accepted) {
				t.Fatalf("project plans did not use the accepted time: %+v, %v", plans, err)
			}
		}},
		{"legacy dependency results", "accepted", func(t *testing.T, q store.Queryer) {
			r := newDependencyResultsReader(q)
			basis, err := r.legacyReportBasis(ctx, workflow(t))
			if err != nil || basis[receipt] != (legacyBlockerBasis{Receipt: receipt, Unchanged: true}) {
				t.Fatalf("legacy dependency basis = %v, %v, want an unchanged basis for %s", basis, err, receipt)
			}
		}},
		{"issue blockers", "accepted", func(t *testing.T, q store.Queryer) {
			var body string
			if err := pool.QueryRow(ctx, `select prosrc from pg_proc where oid = 'issue_blocker_deliveries(text[])'::regprocedure`).Scan(&body); err != nil {
				t.Fatal(err)
			}
			_, statement, _ := strings.Cut(body, "return query")
			statement, _, found := strings.Cut(statement, ";\nend")
			if !found {
				t.Fatalf("issue_blocker_deliveries returns no one statement:\n%s", body)
			}
			rows, err := q.Query(ctx, strings.ReplaceAll(statement, "any(blockers)", "any($1::text[])"), []string{issue})
			if err != nil {
				t.Fatal(err)
			}
			type deliveryCounts struct {
				Blocker                       string
				Integrations, Qualified, Owed int64
			}
			counts, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[deliveryCounts])
			if err != nil || counts != (deliveryCounts{Blocker: issue}) {
				t.Fatalf("planned delivery counts = %+v, %v, want all zero for unchanged work", counts, err)
			}
		}},
	}
	check := func(phase string, indexed bool) {
		for _, c := range cases {
			t.Run(phase+"/"+c.name, func(t *testing.T) {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				q := &explaintest.RecordedTx{Tx: tx}
				c.read(t, q)
				if len(q.Sent) != 1 {
					t.Fatalf("captured %d production statements, want one", len(q.Sent))
				}
				for _, mode := range explaintest.PlanCacheModes {
					plan := explaintest.ExplainBuffered(t, ctx, pool, q.Sent[0], mode, "json")
					requireReportReceiptScan(t, mode, plan, c.alias, indexed)
				}
			})
		}
	}
	check("before migration", false)
	if _, err := storetest.MigrateVersions(ctx, db, []int{migration}); err != nil {
		t.Fatalf("migrate the populated event log: %v", err)
	}
	if _, err := db.BuildOwedIndexes(ctx, nil, nil); err != nil {
		t.Fatalf("build the populated event log's owed index: %v", err)
	}
	check("after migration", true)
}

func TestADependencyBasisReadsFewEventsOfALargeLog(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	const issue, blocker, other, receipt = "LEG-1", "LEG-2", "LEG-3", "receipt"
	write := func(tx pgx.Tx, events string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select key, seq, type, '{"kind":"user","id":"alice"}', payload::jsonb, false, now() from (`+events+`) event (key, seq, type, payload)`, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		write(tx, `values ($1::text, 1, 'issue.updated', '{"blocked_by":["LEG-2"]}')`, issue)
		write(tx, `values ($1::text, 2, $2::text, jsonb_build_object('receipt', $3::text)::text)`, issue, report.Event, receipt)
		write(tx, `select 'LEG-' || (n % 20000 + 2), n, 'issue.updated', '{"changed":["title"]}' from generate_series(1, 200000) n`)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `analyze events`); err != nil {
		t.Fatal(err)
	}
	basisAfter := func(key, payload string) (legacyBlockerBasis, explaintest.Statement) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		write(tx, `values ($1::text, 300000, 'issue.updated', $2::text)`, key, payload)
		q := &explaintest.RecordedTx{Tx: tx}
		basis, err := newDependencyResultsReader(q).legacyReportBasis(ctx, &TaskWorkflow{
			Issue: issue, Attempts: []TaskAttempt{{Report: &report.Receipt{ID: receipt}}}, blockedBy: []string{blocker},
		})
		if err != nil {
			t.Fatal(err)
		}
		return basis[receipt], q.Sent[0]
	}
	var statement explaintest.Statement
	for _, c := range []struct {
		name, issue, payload string
		changed              bool
	}{
		{"its blocker reopens", blocker, `{"changed":["status","closed_at"]}`, true},
		{"its blocker gets another title", blocker, `{"changed":["title"]}`, false},
		{"another issue reopens", other, `{"changed":["status","closed_at"]}`, false},
		{"its blockers are written again", issue, `{"changed":["blocked_by"],"blocked_by":["LEG-2"]}`, true},
	} {
		want := legacyBlockerBasis{Receipt: receipt, Unchanged: true, Changed: c.changed}
		var basis legacyBlockerBasis
		if basis, statement = basisAfter(c.issue, c.payload); basis != want {
			t.Errorf("dependency basis after %s = %+v, want %+v", c.name, basis, want)
		}
	}
	const ownEvents, partsOnOwnEvents, blockerEvents = 2, 3, 10
	const limit = 2 * (partsOnOwnEvents*ownEvents + blockerEvents)
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, ctx, pool, statement, mode, "json")
		var rows float64
		for _, scan := range explaintest.ScanReads(t, plan) {
			if scan.Relation == "events" {
				rows += scan.RowsRead
			}
		}
		if rows > limit {
			t.Errorf("%s read %.0f event rows, want at most %d, each event of the issue and its blocker once in the index and once in the table for each part that needs it:\n%s",
				mode, rows, limit, explaintest.Outline(t, plan))
		}
	}
}

func requireReportReceiptScan(t *testing.T, mode string, plan json.RawMessage, alias string, indexed bool) {
	t.Helper()
	var calls, rows, buffers float64
	for _, scan := range explaintest.ScanReads(t, plan) {
		node := scan.Node
		// PostgreSQL adds a numeric suffix when a statement uses an alias again.
		if scan.Relation != "events" || node.Loops == 0 ||
			(node.Alias != alias && !strings.HasPrefix(node.Alias, alias+"_")) {
			continue
		}
		calls += node.Loops
		rows += scan.RowsRead
		buffers += node.SharedHitBlocks + node.SharedReadBlocks
		t.Logf("%s %s: %.0f event rows, %.0f shared buffers, condition %s",
			mode, node, scan.RowsRead, node.SharedHitBlocks+node.SharedReadBlocks, node.IndexCond)
		if indexed {
			if node.Index != reportReceiptIndex || scan.RowsRead != node.Loops ||
				!strings.Contains(node.IndexCond, "issue_key =") || !strings.Contains(node.IndexCond, "'receipt'::text) =") {
				t.Errorf("%s acceptance scan did not read one row by both %s keys:\n%s", mode, reportReceiptIndex, explaintest.Outline(t, plan))
			}
		} else if scan.RowsRead < 200000 {
			t.Errorf("%s baseline scanned %.0f rows, want at least the 200,000 unrelated events", mode, scan.RowsRead)
		}
	}
	if calls == 0 {
		t.Fatalf("%s did not execute the acceptance scan of %s:\n%s", mode, alias, explaintest.Outline(t, plan))
	}
	top := explaintest.Nodes(t, plan)[0]
	t.Logf("%s acceptance totals: %.0f scan loops, %.0f event rows, %.0f shared buffers (%.0f for the whole query)",
		mode, calls, rows, buffers, top.SharedHitBlocks+top.SharedReadBlocks)
}
