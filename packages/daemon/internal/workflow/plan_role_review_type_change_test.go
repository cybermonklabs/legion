package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// A former review step does not receive its review history after the owner stops the task and
// changes the role's type to testing. The same agent name and step position keep the earlier
// phases row, but only the type of the new step decides whether its task names a reviewed commit.
func TestAPlanRoleChangedFromReviewToTestingReceivesNoReviewedCommit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, generation := root.Key, root.Generation
	give := func(version int, typ plan.Type) {
		given := ownersPlan(t, key, generation, version,
			givenTask(t, "Build the widget, then check it.", "implementer", "critic"))
		given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: typ, Prompt: "Check the change."}}
		mustTake(t, "plan", apply(planID(key, generation, version), given))
	}
	give(1, plan.TypeReview)
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	reportsAtEntry(t, pool, engine, "impl-1", key, generation, claim.RoleImplementer, "", stepCommitW, 0)
	first := roleRowOf(t, pool, engine, key, "critic")
	reportsAtEntry(t, pool, engine, "review-failed", key, generation, "critic", "fail", stepCommitX, first.Entry)
	if got := roleRowNow(t, pool, key, "critic").ReviewedHead; got != stepCommitX {
		t.Fatalf("the review recorded %q, want %s", got, stepCommitX)
	}
	mustTake(t, "stop the task", apply("stop", ownersStop(t, root, "a")))
	give(2, plan.TypeTesting)
	standing := planStandingOf(t, pool, engine, key, generation)
	if got := stepsOfTask(standing.plan, "a"); !slices.Contains(got, "critic/testing") {
		t.Fatalf("the replacement plan's steps = %v, want critic/testing", got)
	}
	reportsAtEntry(t, pool, engine, "impl-2", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
	second := roleRowOf(t, pool, engine, key, "critic")
	if second.Entry <= first.Entry {
		t.Fatalf("the testing step's entry = %d, want a new entry after %d", second.Entry, first.Entry)
	}
	if strings.Contains(second.EntryTask, reviewround.CommitLabel) {
		t.Errorf("the testing step received review history: %s", second.EntryTask)
	}
}
