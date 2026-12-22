package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A role whose step has reviewed keeps the type it reviewed under while its task runs: once the
// critic's review of task a recorded its reviewed head, a later version that gives the critic
// another type (testing, or none) changes the running task beyond its text, so it is refused,
// naming the task, and the plan, the critic's type and its reviewed head stand as they were
// (plan.RunningChange: a started task takes a change of its text alone). No step of the task can
// then run as a role of another type over the review's history.
func TestAPlanRoleChangedFromReviewToTestingReceivesNoReviewedCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		typ  plan.Type
	}{
		{"testing", plan.TypeTesting},
		{"omitted type", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			apply := applyFacts(t, pool, engine)
			root := stepRoot(t, pool, phase.Admitted)
			key, generation := root.Key, root.Generation
			// The tester attests the implementer's work in each version: critic, of no type in the
			// version that omits it, attests nothing there.
			given := func(version int, typ plan.Type) intake.PlanGiven {
				given := ownersPlan(t, key, generation, version,
					givenTask(t, "Build the widget, then check it.", "implementer", "critic", "tester"))
				given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: typ, Prompt: "Check the change."}}
				return given
			}
			mustTake(t, "plan", apply(planID(key, generation, 1), given(1, plan.TypeReview)))
			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			reportsAtEntry(t, pool, engine, "impl-1", key, generation, claim.RoleImplementer, "", stepCommitW, 0)
			first := roleEntryRowOf(t, pool, engine, key, "critic")
			reportsAtEntry(t, pool, engine, "review-failed", key, generation, "critic", "fail", stepCommitX, first.Entry)
			if got := rowNowOf(t, pool, key, "critic").ReviewedHead; got != stepCommitX {
				t.Fatalf("the review recorded %q, want %s", got, stepCommitX)
			}
			before := planStandingOf(t, pool, engine, key, generation)
			id := planID(key, generation, 2)
			assertPlanRefusal(t, pool, engine, key, generation, id, apply(id, given(2, tc.typ)), runningRefusal(), before)
			if got := rowNowOf(t, pool, key, "critic").ReviewedHead; got != stepCommitX {
				t.Fatalf("the critic's reviewed head after the refused version = %q, want %s as its review left it", got, stepCommitX)
			}
		})
	}
}

// A keyed role that has reviewed keeps its agent and type while its task runs: once critic:one's
// review of task a failed, a later version that gives the critic step to critic:two as a role of
// the type testing changes the running task beyond its text, so it is refused, naming the task,
// and the plan and the agent's reviewed head stand as they were (plan.RunningChange). No other
// agent, of either type, can take over the step and the review's history while the task runs.
func TestAPlanRolesAgentChangeWhileTestingCannotInheritReviewHistory(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, generation := root.Key, root.Generation
	given := func(version int, typ plan.Type, agent string) intake.PlanGiven {
		given := ownersPlan(t, key, generation, version, givenTask(t, "Build and check.", "implementer", "critic:"+agent))
		given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: typ, Prompt: "Check."}}
		return given
	}
	mustTake(t, "the role version", apply(planID(key, generation, 1), given(1, plan.TypeReview, "one")))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	reportsAtEntry(t, pool, engine, "impl-one", key, generation, claim.RoleImplementer, "", stepCommitW, 0)
	first := roleEntryRowOf(t, pool, engine, key, "critic")
	reportsAtEntry(t, pool, engine, "review-one", key, generation, "critic", "fail", stepCommitX, first.Entry)
	before := planStandingOf(t, pool, engine, key, generation)
	id := planID(key, generation, 2)
	assertPlanRefusal(t, pool, engine, key, generation, id, apply(id, given(2, plan.TypeTesting, "two")), runningRefusal(), before)
	if got := rowNowOf(t, pool, key, "critic").ReviewedHead; got != stepCommitX {
		t.Fatalf("the critic's reviewed head after the refused version = %q, want %s as critic:one's review left it", got, stepCommitX)
	}
}
