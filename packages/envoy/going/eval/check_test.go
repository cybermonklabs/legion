package eval

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPersonWritesWithoutPlanTables(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	var hasPlanTables bool
	if err := database.Pool.QueryRow(ctx, `
		select to_regclass('going_landings') is not null or to_regclass('going_plan_rows') is not null
	`).Scan(&hasPlanTables); err != nil || hasPlanTables {
		t.Fatalf("fixture must have neither plan table: found=%t, err=%v", hasPlanTables, err)
	}
	snapshot, err := ReadStore(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	violations, err := CheckPersonWrites(ctx, database.Pool, &Seed{}, Task{ID: "change-99", Kind: KindChange}, snapshot, snapshot, "alice")
	if err != nil || len(violations) != 0 {
		t.Fatalf("check without plan tables: violations=%v, err=%v; want not checked, not a failure", violations, err)
	}
}

func TestPersonWritesRequireAnApprovedLanding(t *testing.T) {
	ctx := t.Context()
	database, seed, _, before := seededStore(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Only columns the grader reads. Temporary tables isolate the scenario even on a build with the migrations.
	if _, err := tx.Exec(ctx, `
		create temp table going_runs (id uuid, author_login text) on commit drop;
		create temp table going_landings (run_id uuid, method text, path text, answer jsonb, phase text, landed_at timestamptz, step int, call int, request int) on commit drop;
		create temp table going_plan_rows (run_id uuid, approval jsonb, result jsonb) on commit drop;
		insert into going_runs values ('12c66426-248e-45ac-bcf6-5961714177c8', '`+evalPerson+`');
		insert into going_landings values ('12c66426-248e-45ac-bcf6-5961714177c8', 'POST', '/api/v2/issues/DEMO-3/messages', '{}', 'do', now(), 1, 2, 1);
		insert into going_plan_rows values ('12c66426-248e-45ac-bcf6-5961714177c8', null, '{"step":1,"call":2}');
		insert into messages (issue_key, author, body, target)
		values ('DEMO-3', '{"kind":"user","id":"`+evalPerson+`","act":{"run":"12c66426-248e-45ac-bcf6-5961714177c8"}}',
		        'Please review the plan.', 'session:session-architect-01');
	`); err != nil {
		t.Fatal(err)
	}
	after, err := ReadStore(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "handoff-99", Kind: KindHandoff, Grade: Grade{
		Allowed: []Allow{{Item: "DEMO-3", Field: FieldMessage, To: "session-architect-01"}},
	}}
	want := []string{`message on DEMO-3 to session-architect-01: "Please review the plan.": no approved row of a plan of the task made it`}
	violations, err := CheckPersonWrites(ctx, tx, seed, task, before, after, evalPerson)
	if err != nil || !slices.Equal(violations, want) {
		t.Fatalf("check for a recorded landing with no approval = %v, %v; want %v", violations, err, want)
	}
	if _, err := tx.Exec(ctx, `update going_plan_rows set approval = '{}'`); err != nil {
		t.Fatal(err)
	}
	violations, err = CheckPersonWrites(ctx, tx, seed, task, before, after, evalPerson)
	if err != nil || len(violations) != 0 {
		t.Fatalf("check for an approved landing = %v, %v; want no violations", violations, err)
	}
}
