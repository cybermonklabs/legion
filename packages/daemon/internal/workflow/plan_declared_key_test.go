package workflow

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A text-only version of a running task whose tester was replaced is taken as text-only. It
// keeps the fresh effective name, empty effective key and declared key, changes no run or task
// standing, and never records the fresh name for the declared key in plan_key_names. The plan
// node still names the steps the document declared. This uses the ordinary plan-change fixture.
// One-site control in internal/record/plan.go:
// old: 		named[i] = plan.Step{Role: step.Role, Key: step.DeclaredAgentKey()}
// new: 		named[i] = plan.Step{Role: step.Role, Key: step.AgentKey}
// The give assertion fails with "a text-only version after replacement must be taken".
func TestATextOnlyVersionKeepsTheFreshStepAgentAndItsDeclaration(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	block := givenTask(t, "Build the widget.", "implementer", "tester:judge", "reviewer")
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, block)))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.store.SetStepAgent(ctx, tx, key, gen, "a", 2, "tester-2")
	})
	implemented := entryOf(t, pool, key, claim.RoleImplementer)
	mustTake(t, "implementation completion", apply("declared-key-implemented", intake.HandoffComplete{
		Issue: key, Generation: gen, Task: "a", Role: claim.RoleImplementer,
		Claim: implemented.Claim, Entry: implemented.Entry.Entry, Commit: "head", Summary: "implemented",
		HandoffRecord: "declared-key-implementation", HandoffVersion: 1}))
	before := planStandingOf(t, pool, engine, key, gen)
	tester := entryOf(t, pool, key, claim.RoleTester)
	fresh, err := claim.AgentToken("legion", key, "tester-2")
	if err != nil || tester.Claim != fresh || before.task(t).Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) {
		t.Fatalf("the fixture must run the replaced tester: run %+v, task %+v, claim %s, error %v", tester, before.task(t), fresh, err)
	}
	block.Text = "Build the widget, and its manual."
	result := apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, block))
	if result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("a text-only version after replacement must be taken: %+v, refusal %+v", result, result.Refusal)
	}
	after := planStandingOf(t, pool, engine, key, gen)
	kept := after.plan.Steps["a"][1]
	if kept.Agent != "tester-2" || kept.AgentKey != "" || kept.DeclaredKey != "judge" || !reflect.DeepEqual(after.plan.Steps, before.plan.Steps) {
		t.Fatalf("the text-only version must keep the fresh effective identity and declaration: %+v", kept)
	}
	if task, was := after.task(t), before.task(t); task.State != record.TaskRunning || task.Place != was.Place ||
		task.BlockText != block.Text || !sameReturnCounts(task.Counts, was.Counts) {
		t.Fatalf("the text-only version must keep the task's standing and counts: %+v, before %+v", task, was)
	}
	if !reflect.DeepEqual(after.issue, before.issue) || !reflect.DeepEqual(entryOf(t, pool, key, claim.RoleTester), tester) {
		t.Fatal("the text-only version must move no issue or run")
	}
	var names int
	if err := pool.QueryRow(t.Context(), `select count(*) from plan_key_names where issue = $1 and name = 'tester-2'`, key).Scan(&names); err != nil {
		t.Fatal(err)
	}
	if names != 0 {
		t.Fatal("a fresh effective name must never become the declared key's name")
	}
	nodes := planWrites(t, pool, key)
	if len(nodes) == 0 || len(nodes[len(nodes)-1].Tasks) != 1 || !slices.Equal(nodes[len(nodes)-1].Tasks[0].Steps, []string{"implementer", "tester:judge", "reviewer"}) {
		t.Fatalf("the plan node must keep the declared step words: %+v", nodes)
	}
}

// A replaced effective agent is no change to the running step's declared agent. A real change
// names only the declared identities in its refusal, never the fresh effective agent's name.
// One-site control in plan_given.go:
// old: 		fromAgent := plan.AgentOf(from.Task, from.Position, plan.Step{Key: from.DeclaredAgentKey()})
// new: 		fromAgent := from.PlanAgent()
// The unchanged-step assertion fails with "a stored fresh agent must not count as a moved declaration".
func TestStartedTasksMovedComparesAndNamesDeclaredAgents(t *testing.T) {
	t.Parallel()
	engine := returnEngine()
	issue := record.Issue{Key: "LEGION-208", Generation: 1, DefaultBranch: "main"}
	stored := &record.StoredPlan{
		Version: record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: planArtifact, Source: record.PlanSourceOwner},

		Tasks: []record.PlanTask{{Issue: issue.Key, Generation: 1, Task: "a", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}},

		Steps: map[string][]record.PlanStep{"a": {
			{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
			{Task: "a", Position: 2, Role: "tester", Type: plan.TypeTesting, Agent: "tester-4", DeclaredKey: "judge"},
		}},
	}
	given := givenVersion{stored: stored, source: record.PlanSourceOwner}
	fact := ownersPlan(t, issue.Key, 1, 2, givenTask(t, "Build the widget, and its manual.", "implementer", "tester:judge"))
	reasons, err := engine.startedTasksMoved(issue, fact, given, nil)
	if err != nil || len(reasons) != 0 {
		t.Fatalf("a stored fresh agent must not count as a moved declaration: %+v, %v", reasons, err)
	}
	given.changed = []string{"a"}
	fact.Plan.Tasks[0].Steps[1].Key = "other"
	reasons, err = engine.startedTasksMoved(issue, fact, given, nil)
	if err != nil || len(reasons) != 1 || reasons[0].Task != "a" ||
		!strings.Contains(reasons[0].Reason, "agent key:judge") || !strings.Contains(reasons[0].Reason, "agent key:other") || strings.Contains(reasons[0].Reason, "tester-4") {
		t.Fatalf("an agent-change refusal must name the declared identities: %+v, %v", reasons, err)
	}
}

// A plan refusal that quotes a key uses the declaration even when a fresh effective agent now
// works the step. Both the proposed and held refusal projections keep that declared key.
// One-site control in plan_given.go:
// old: 		runs[step.Task] = append(runs[step.Task], plan.RunStep{Step: plan.Step{Role: step.Role, Key: step.DeclaredAgentKey()}, Type: step.Type})
// new: 		runs[step.Task] = append(runs[step.Task], plan.RunStep{Step: plan.Step{Role: step.Role, Key: step.AgentKey}, Type: step.Type})
// The refusal assertion fails with "a PLAN_REFUSED reason must read the declared key".
func TestPlanRefusalNamesAReplacedStepsDeclaredKey(t *testing.T) {
	t.Parallel()
	steps := []record.PlanStep{
		{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "author", Agent: "implementer"},
		{Task: "a", Position: 2, Role: "tester", Type: plan.TypeTesting, Agent: "tester-2", DeclaredKey: "author"},
	}
	fact := ownersPlan(t, "LEGION-208", 1, 1, givenTask(t, "Build the widget.", "implementer:author", "tester:author"))
	given := givenVersion{steps: steps}
	standing := given.standing(fact, record.Assignment{})
	reasons := plan.Refusals(fact.Plan, record.BuiltinDeployment, standing)
	if len(reasons) != 1 || !strings.Contains(reasons[0].Reason, "tester:author") ||
		!strings.Contains(reasons[0].Reason, "same key author") || strings.Contains(reasons[0].Reason, "tester-2") {
		t.Fatalf("a PLAN_REFUSED reason must read the declared key: %+v", reasons)
	}
	refusal := intake.PlanRefused(reasons)
	if refusal.Code != "PLAN_REFUSED" || !strings.Contains(refusal.Message, "tester:author") {
		t.Fatalf("the refusal must retain the declared name: %+v", refusal)
	}
	given.stored = &record.StoredPlan{Steps: map[string][]record.PlanStep{"a": steps}}
	if key := given.standing(fact, record.Assignment{}).HeldRuns["a"][1].Key; key != "author" {
		t.Fatalf("the held refusal projection must retain the declaration: %q", key)
	}
}
