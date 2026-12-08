package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const (
	// planStepAgentVersion is the version of the migration this file tests, so the test can
	// migrate through everything before it whatever lands beside it.
	planStepAgentVersion = 20261128145833
	// planStepAgentRelease names the release whose way back that migration's header carries, as
	// a failure to read the block names it.
	planStepAgentRelease = "the release that names each step's agent"
)

// planStepAgents is each plan_steps row of the store, as `<issue> <generation>/<task>/<position>
// <agent>`, ordered by those four: what the migration names, and what the way back drops.
func planStepAgents(t *testing.T, store *Store) []string {
	t.Helper()
	return rowsAsText(t, store, `select issue || ' ' || generation || '/' || task || '/' || position || ' ' || agent
		from plan_steps order by issue, generation, task, position`)
}

// seedPlanSteps writes the plan of issue at generation, one task `a`, with steps, each a role and
// its agent key: the rows a plan_steps read finds, without the name of any agent.
func seedPlanSteps(t *testing.T, store *Store, issue string, generation int, steps ...[2]string) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool().Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, $2, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`, issue, generation); err != nil {
		t.Fatalf("seed the plan of %s at generation %d: %v", issue, generation, err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		values ($1, $2, 'a', 1, 'Build the widget.', 'waiting')`, issue, generation); err != nil {
		t.Fatalf("seed the task of %s at generation %d: %v", issue, generation, err)
	}
	for i, step := range steps {
		if _, err := store.Pool().Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key)
			values ($1, $2, 'a', $3, $4, 'implementation', $5)`, issue, generation, i+1, step[0], step[1]); err != nil {
			t.Fatalf("seed step %d of %s at generation %d: %v", i+1, issue, generation, err)
		}
	}
}

// 20261128145833 adds the name of each step's agent (record.PlanStep.Agent) and names every row
// it finds: for the rows here, the names record.NameAgents gives the two versions in turn, a case
// where the two agree (the migration's header says where they differ). A step with no key is
// named for its role, which named its agent in the release before. A step of the key owner has no
// name, since its agent is the issue's own architect. A step of any other key, a row a later
// release wrote before a rollback, takes the role of the key's first row of its issue, by
// generation, task and place: key k's first step is the implementer's in generation 1 and the
// tester's in generation 2, and every step of k is named implementer, as NameAgents names the two
// versions in turn. A key is an issue's own: the same key on another issue names another agent. A
// name written after the migration reads back as it was written, through a store reopened as a
// daemon restart reopens it, and the column refuses null, which the plan read cannot scan.
func TestThePlanStepAgentMigrationNamesEveryStepItFinds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, planStepAgentVersion-1)
	seedPlanSteps(t, store, "LEGION-208", 1,
		[2]string{"implementer", "k"}, [2]string{"tester", "k"}, [2]string{"reviewer", ""}, [2]string{"acceptance", "owner"})
	seedPlanSteps(t, store, "LEGION-208", 2, [2]string{"tester", "k"}, [2]string{"reviewer", ""})
	seedPlanSteps(t, store, "LEGION-209", 1, [2]string{"reviewer", "k"}, [2]string{"implementer", ""})
	if _, err := store.Pool().Exec(ctx, "update plan_steps set agent = 'x'"); err == nil || !strings.Contains(err.Error(), "agent") {
		t.Fatalf("writing agent before the migration = %v, want the column to be unknown: the fixture is not the old shape", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the step's agent: %v", err)
	}
	first := record.NameAgents(nil, nil, nil, []record.PlanStep{
		{Generation: 1, Task: "a", Position: 1, Role: "implementer", AgentKey: "k"}, {Generation: 1, Task: "a", Position: 2, Role: "tester", AgentKey: "k"},
		{Generation: 1, Task: "a", Position: 3, Role: "reviewer"}, {Generation: 1, Task: "a", Position: 4, Role: "acceptance", AgentKey: "owner"}})
	second := record.NameAgents(first, nil, nil, []record.PlanStep{
		{Generation: 2, Task: "a", Position: 1, Role: "tester", AgentKey: "k"}, {Generation: 2, Task: "a", Position: 2, Role: "reviewer"}})
	if second[0].Agent != "implementer" {
		t.Fatalf("NameAgents named key k %q in generation 2, want implementer, its generation 1 name: the case is not the one this test holds", second[0].Agent)
	}
	var want []string
	for _, step := range append(first, second...) {
		want = append(want, fmt.Sprintf("LEGION-208 %d/%s/%d %s", step.Generation, step.Task, step.Position, step.Agent))
	}
	want = append(want, "LEGION-209 1/a/1 reviewer", "LEGION-209 1/a/2 implementer")
	if got := planStepAgents(t, store); !slices.Equal(got, want) {
		t.Fatalf("the steps after the migration = %q, want %q: each key named for the role of its first row of the issue, each step with no key for its role, and the owner's step unnamed", got, want)
	}
	readSteps := func(st *Store) []record.PlanStep {
		t.Helper()
		var plan *record.StoredPlan
		if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
			plan, err = record.NewStore().Plan(ctx, tx, "LEGION-208", 1)
			return err
		}); err != nil {
			t.Fatalf("read the plan: %v", err)
		}
		if plan == nil {
			t.Fatal("the plan of LEGION-208 at generation 1 is gone after the migration")
		}
		return plan.Steps["a"]
	}
	if steps := readSteps(store); len(steps) != 4 || steps[0].AgentName() != "implementer" || steps[3].AgentName() != "" {
		t.Fatalf("the steps of generation 1 read after the migration = %+v, want the key's first named implementer and the owner's unnamed", steps)
	}

	if _, err := store.Pool().Exec(ctx, "update plan_steps set agent = 'implementer-2' where issue = 'LEGION-208' and generation = 1 and position = 3"); err != nil {
		t.Fatalf("name the third step's agent: %v", err)
	}
	for _, st := range []*Store{store, reopenStore(t, store)} {
		if got := readSteps(st)[2].Agent; got != "implementer-2" {
			t.Fatalf("the third step's agent reads %q, want implementer-2 as it was written", got)
		}
	}
	if _, err := store.Pool().Exec(ctx, "update plan_steps set agent = null"); err == nil || !strings.Contains(err.Error(), "null value") {
		t.Fatalf("setting agent to null = %v, want the not-null constraint to refuse it", err)
	}
}

// The way back the header gives, its last paragraph (migrations.WayBack), drops the column and the
// migration's version row, so the release before boots over a plan_steps it knows, and the roll
// forward then adds the column again and names every step again: a step the release before stored
// with no name is named as any step the migration finds.
func TestThePlanStepAgentWayBackDropsTheColumnAndTheRollForwardNamesEveryStepAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	seedPlanSteps(t, store, "LEGION-208", 1, [2]string{"implementer", ""}, [2]string{"tester", ""}, [2]string{"acceptance", "owner"})
	const column = `select count(*)::text from information_schema.columns where table_schema = 'public' and table_name = 'plan_steps' and column_name = 'agent'`
	const version = `select count(*)::text from schema_version where version = 20261128145833`
	if got := planStepAgents(t, store); !slices.Equal(got, []string{"LEGION-208 1/a/1 ", "LEGION-208 1/a/2 ", "LEGION-208 1/a/3 "}) {
		t.Fatalf("the steps written past NameAgents = %q, want each with no name: the fixture is not a step written with none", got)
	}

	if _, err := store.Pool().Exec(ctx, wayBackOf(t, planStepAgentVersion, planStepAgentRelease), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back as one transaction: %v", err)
	}
	if got := append(rowsAsText(t, store, column), rowsAsText(t, store, version)...); !slices.Equal(got, []string{"0", "0"}) {
		t.Fatalf("after the way back the column and the version row = %v, want neither", got)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got, want := planStepAgents(t, store), []string{"LEGION-208 1/a/1 implementer", "LEGION-208 1/a/2 tester", "LEGION-208 1/a/3 "}; !slices.Equal(got, want) {
		t.Fatalf("the steps after the roll forward = %q, want %q: each named again for its role, the owner's with none", got, want)
	}
}
