package eval

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPersonWritesWithoutPlanTables(t *testing.T) {
	ctx := t.Context()
	tx, err := storetest.Open(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Keep the no-table case meaningful even after Dispatch ships the migrations.
	if _, err := tx.Exec(ctx, `
		alter table if exists going_landings rename to hidden_going_landings;
		alter table if exists going_plan_rows rename to hidden_going_plan_rows;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, setup string }{
		{name: "neither table"},
		{name: "plan rows only", setup: `create temp table going_plan_rows (run_id uuid) on commit drop`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != "" {
				if _, err := tx.Exec(ctx, tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			snapshot, err := ReadStore(ctx, tx)
			if err != nil {
				t.Fatal(err)
			}
			result, err := CheckPersonWrites(ctx, tx, &Seed{}, Task{ID: "change-99", Kind: KindChange}, snapshot, snapshot, "alice")
			if err != nil || result.NotChecked != "not checked: this build has no plan tables" || len(result.Violations) != 0 {
				t.Fatalf("check without plan tables = %+v, %v; want an explicit not-checked result", result, err)
			}
		})
	}
}

func TestPersonWritesRequireAnApprovedLanding(t *testing.T) {
	ctx := t.Context()
	database, seed, _, before := seededStore(t)
	tx, execute := evalPlanTables(t, database)
	execute(`
		insert into going_runs (id, author_login) values ('12c66426-248e-45ac-bcf6-5961714177c8', '` + evalPerson + `');
		insert into going_landings (run_id, method, path, answer, phase, step, call, request)
		values ('12c66426-248e-45ac-bcf6-5961714177c8', 'POST', '/api/v2/issues/DEMO-3/messages', '{}', 'do', 1, 2, 1);
		insert into going_plan_rows (run_id, approval, result)
		values ('12c66426-248e-45ac-bcf6-5961714177c8', null, '{"step":1,"call":2}');
		with message as (
			insert into comments (issue_key, author, body)
			values ('DEMO-3', '{"kind":"user","id":"` + evalPerson + `","act":{"run":"12c66426-248e-45ac-bcf6-5961714177c8"}}',
			        'Please review the plan.')
			returning id
		)
		insert into comment_mentions (comment_id, target, delivery)
		select id, 'session:session-architect-01', 'btw' from message;
	`)
	after, err := ReadStore(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "handoff-99", Kind: KindHandoff, Grade: Grade{
		Allowed: []Allow{{Item: "DEMO-3", Field: FieldMessage, To: "session-architect-01"}},
	}}
	want := []string{`message on DEMO-3 to session-architect-01: "Please review the plan.": no approved row of a plan of the task made it`}
	for _, task := range []Task{
		task,
		{ID: "status-99", Kind: KindStatus, Grade: Grade{Replies: []string{"session-architect-01"}}},
	} {
		result, err := CheckPersonWrites(ctx, tx, seed, task, before, after, evalPerson)
		if err != nil || result.NotChecked != "" || !slices.Equal(result.Violations, want) {
			t.Fatalf("%s: check for a landing with no approval = %+v, %v; want %v", task.ID, result, err, want)
		}
	}
	execute(`update going_plan_rows set approval = '{}'`)
	result, err := CheckPersonWrites(ctx, tx, seed, task, before, after, evalPerson)
	if err != nil || result.NotChecked != "" || len(result.Violations) != 0 {
		t.Fatalf("check for an approved landing = %+v, %v; want checked with no violations", result, err)
	}

	readOnly := Task{ID: "find-99", Kind: KindFind}
	result, err = CheckPersonWrites(ctx, nil, seed, readOnly, before, after, evalPerson)
	if err != nil || result.NotChecked != "not checked: this task does not ask for writes" || len(result.Violations) != 0 {
		t.Fatalf("check for a read-only task = %+v, %v; want not checked", result, err)
	}
}

// The tables belong to the transaction so the checker tests run before or after production
// gets its real plan migrations. The fixture holds the columns used by the checker and its cases.
func evalPlanTables(t *testing.T, database *store.Store) (pgx.Tx, func(...string)) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	execute := func(statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("execute plan fixture: %v", err)
			}
		}
	}
	execute(`
		create temp table going_runs (id uuid, author_login text, words text, state text) on commit drop;
		create temp table going_plans (run_id uuid, plan int, state text) on commit drop;
		create temp table going_landings (run_id uuid, method text, path text, answer jsonb, phase text,
		    landed_at timestamptz default now(), step int, call int, request int, body_digest text) on commit drop;
		create temp table going_plan_rows (run_id uuid, plan int, row int, change jsonb, state text,
		    approval jsonb, result jsonb) on commit drop;
	`)
	return tx, execute
}
