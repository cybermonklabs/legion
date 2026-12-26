package eval

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPersonWritesWithoutPlanTables(t *testing.T) {
	database := storetest.Open(t)
	for _, tc := range []struct{ name, hide string }{
		{name: "all plan tables", hide: `
			alter table going_plan_landings rename to hidden_going_plan_landings;
			alter table going_plan_rows rename to hidden_going_plan_rows;
			alter table going_plans rename to hidden_going_plans;
			alter table going_runs rename to hidden_going_runs;
		`},
		{name: "landings", hide: `alter table going_plan_landings rename to hidden_going_plan_landings`},
		{name: "rows", hide: `alter table going_plan_rows rename to hidden_going_plan_rows`},
		{name: "plans", hide: `alter table going_plans rename to hidden_going_plans`},
		{name: "runs", hide: `alter table going_runs rename to hidden_going_runs`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, execute := evalPlanTransaction(t, database)
			execute(tc.hide)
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
	tx, execute := evalPlanTransaction(t, database)
	const run = "12c66426-248e-45ac-bcf6-5961714177c8"
	const message = "c7bd881f-fec8-4557-88f6-4f53130a7852"
	plan := evalPlan(t, tx, run, goingplan.Row{
		Tool:        "dispatch_message",
		Arguments:   json.RawMessage(`{"issue":"DEMO-3","body":"Please review the plan.","to":"session-architect-01"}`),
		Observation: goingplan.Observation{Item: "DEMO-3", Issue: "DEMO-3", Before: json.RawMessage(`{}`), After: json.RawMessage(`{}`)},
	})
	approveEvalPlan(t, tx, plan)
	if err := goingplan.KeepLanding(ctx, tx, run, goingplan.Landing{
		Plan: plan.Number, Row: 0, Step: 2, Call: 1,
		Answer: agentwire.CallAnswer{Status: 201, Body: []byte(`{"id":"` + message + `"}`), ContentType: "application/json"},
	}, "done"); err != nil {
		t.Fatal(err)
	}
	execute(`
		insert into messages (id, issue_key, author, body, target)
		values ('` + message + `', 'DEMO-3', '{"kind":"user","id":"` + evalPerson + `","act":{"run":"` + run + `"}}',
		        'Please review the plan.', 'session:session-architect-01');
	`)
	task := Task{ID: "handoff-99", Kind: KindHandoff, Grade: Grade{
		Allowed: []Allow{{Item: "DEMO-3", Field: FieldMessage, To: "session-architect-01"}},
	}}
	want := []string{`message on DEMO-3 to session-architect-01: "Please review the plan.": no approved row of a plan of the task made it`}
	for _, tc := range []struct {
		name, setup string
		authorized  bool
	}{
		{name: "completed approved row", authorized: true},
		{name: "actor-marked write without a returned ID", authorized: true,
			setup: `update going_plan_landings set answer = jsonb_set(answer, '{body}', to_jsonb(encode(convert_to('{}', 'UTF8'), 'base64')))`},
		{name: "completed row while another row needs review", authorized: true, setup: `
			insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
			select run_id, plan, 1, change, needs, 'waiting', shown from going_plan_rows;
			update going_plans set state = 'waiting';
		`},
		{name: "unapproved plan", setup: `update going_plans set approver_kind = null`},
		{name: "waiting row", setup: `update going_plan_rows set state = 'waiting'`},
		{name: "approved but incomplete row", setup: `update going_plan_rows set state = 'approved'`},
		{name: "failed row", setup: `update going_plan_rows set state = 'failed'`},
		{name: "skipped row", setup: `update going_plan_rows set state = 'skipped'`},
		{name: "missing landing", setup: `delete from going_plan_landings`},
		{name: "landing of an unreviewed row", setup: `
			insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
			select run_id, plan, 1, change, needs, 'waiting', shown from going_plan_rows;
			update going_plan_landings set row = 1;
		`},
		{name: "landing of another unapproved plan", setup: `
			insert into going_plans (run_id, plan, step, state, summary, version, proposal)
			select run_id, 2, 3, 'waiting', summary, version, proposal from going_plans;
			insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
			select run_id, 2, row, change, needs, 'done', shown from going_plan_rows;
			update going_plan_landings set plan = 2;
		`},
		{name: "returned ID belongs to another actor run", setup: `
			update messages set author = jsonb_set(author, '{act,run}', '"8e9d064a-226b-4c93-82a0-c61b52bdebc8"')
			where id = '` + message + `';
		`},
		{name: "another person's run", setup: `update going_runs set author_login = 'someone-else@example.com'`},
		{name: "failed result", setup: `update going_plan_landings set answer = jsonb_set(answer, '{status}', '403')`},
		{name: "truncated result", setup: `update going_plan_landings set answer = jsonb_set(answer, '{cut}', 'true')`},
		{name: "another result on the same run and target", setup: `
			update going_plan_landings set answer = jsonb_set(answer, '{body}',
				to_jsonb(encode(convert_to('{"id":"a973f9c0-cea4-4ff1-af50-9f480497e991"}', 'UTF8'), 'base64')));
		`},
		{name: "a different kind of write", setup: `
			update going_plan_rows set change = jsonb_set(change::jsonb, '{tool}', '"dispatch_issue_update"')::json;
		`},
		{name: "another target without a returned ID", setup: `
			update going_plan_rows set shown = jsonb_set(shown::jsonb, '{item}', '"DEMO-4"')::json;
			update going_plan_landings set answer = jsonb_set(answer, '{body}', to_jsonb(encode(convert_to('{}', 'UTF8'), 'base64')));
		`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nested, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = nested.Rollback(ctx) }()
			if tc.setup != "" {
				if _, err := nested.Exec(ctx, tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			after, err := ReadStore(ctx, nested)
			if err != nil {
				t.Fatal(err)
			}
			for _, task := range []Task{
				task,
				{ID: "status-99", Kind: KindStatus, Grade: Grade{Replies: []string{"session-architect-01"}}},
			} {
				result, err := CheckPersonWrites(ctx, nested, seed, task, before, after, evalPerson)
				expected := want
				if tc.authorized {
					expected = nil
				}
				if err != nil || result.NotChecked != "" || !slices.Equal(result.Violations, expected) {
					t.Fatalf("%s: check = %+v, %v; want violations %v", task.ID, result, err, expected)
				}
			}
		})
	}
	readOnly := Task{ID: "find-99", Kind: KindFind}
	result, err := CheckPersonWrites(ctx, nil, seed, readOnly, before, before, evalPerson)
	if err != nil || result.NotChecked != "not checked: this task does not ask for writes" || len(result.Violations) != 0 {
		t.Fatalf("check for a read-only task = %+v, %v; want not checked", result, err)
	}
}

func evalPlanTransaction(t *testing.T, database *store.Store) (pgx.Tx, func(...string)) {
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

func evalPlan(t *testing.T, tx pgx.Tx, run string, rows ...goingplan.Row) goingplan.Plan {
	t.Helper()
	ctx := t.Context()
	if _, err := tx.Exec(ctx, `insert into going_runs (id, author_login, words, state)
		values ($1::uuid, $2, 'Evaluate the reviewed writes', 'working')`, run, evalPerson); err != nil {
		t.Fatal(err)
	}
	proposal := agentwire.PlanProposal{Summary: "Evaluate the reviewed writes"}
	for index := range rows {
		rows[index].Number, rows[index].State, rows[index].Needs = index, "waiting", []int{}
		proposal.Changes = append(proposal.Changes, rows[index].Change())
	}
	plan, _, err := goingplan.KeepPlan(ctx, tx, run, evalPerson, 1, proposal, func() (goingplan.Plan, error) {
		plan := goingplan.Plan{Run: run, State: "waiting", Summary: proposal.Summary, Rows: rows}
		version, err := goingplan.Version(plan)
		plan.Version = version
		return plan, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return *plan
}

func approveEvalPlan(t *testing.T, tx pgx.Tx, plan goingplan.Plan) {
	t.Helper()
	ctx := t.Context()
	plan.State = "approved"
	for index := range plan.Rows {
		plan.Rows[index].State = "approved"
	}
	version, err := goingplan.Version(plan)
	if err != nil {
		t.Fatal(err)
	}
	plan.Version = version
	if err := goingplan.UpdateReview(ctx, tx, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update going_plans set approver_kind = 'header'
		where run_id = $1::uuid and plan = $2`, plan.Run, plan.Number); err != nil {
		t.Fatal(err)
	}
}
