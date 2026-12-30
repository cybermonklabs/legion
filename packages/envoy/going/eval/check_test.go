package eval

import (
	"context"
	"fmt"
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
	if _, err := tx.Exec(ctx, `
		alter table going_plan_landings rename to hidden_going_plan_landings;
		alter table going_plans rename to hidden_going_plans;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, setup string }{
		{name: "neither table"},
		{name: "plans only", setup: `create temp table going_plans (run_id uuid) on commit drop`},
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
	const run, message = "12c66426-248e-45ac-bcf6-5961714177c8", "5d1c1d8e-7a5e-4c43-9f0e-2b2f5f0c9a11"
	plannedRun(execute, run, "waiting", landed{answer: `{"status": 201, "body": {"id": "` + message + `"}}`})
	execute(`
		insert into messages (id, issue_key, author, body, target)
		values ('` + message + `', 'DEMO-3', '{"kind":"user","id":"` + evalPerson + `","act":{"run":"` + run + `"}}',
		        'Please review the plan.', 'session:session-architect-01');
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
			t.Fatalf("%s: check for a landing of a plan nobody approved = %+v, %v; want %v", task.ID, result, err, want)
		}
	}
	execute(`update going_plans set state = 'done'`)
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
	return tx, execute
}

type landed struct{ answer, effect string }

func plannedRun(execute func(...string), run, planState string, landings ...landed) {
	execute(`insert into going_runs (id, author_login, words, state) values ('`+run+`', '`+evalPerson+`', 'a change', 'done')`,
		`insert into going_plans (run_id, plan, step, state, summary, version, proposal) values ('`+run+`', 1, 1, '`+planState+`', 'plan', 'v1', '{}')`)
	for row, landing := range landings {
		effect := "null"
		if landing.effect != "" {
			effect = "'" + landing.effect + "'"
		}
		execute(
			fmt.Sprintf(`insert into going_plan_rows (run_id, plan, row, change, needs, state, shown) values ('%s', 1, %d, '{}', '{}', 'done', '{}')`, run, row),
			fmt.Sprintf(`insert into going_plan_landings (run_id, plan, row, step, call, answer, effect) values ('%s', 1, %d, %d, 1, '%s', %s)`,
				run, row, row+2, landing.answer, effect))
	}
}
