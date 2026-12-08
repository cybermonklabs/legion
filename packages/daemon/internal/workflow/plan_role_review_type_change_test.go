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

// Changing a review role to testing suppresses both review sentences but keeps the same agent's
// earlier history. Changing it back to review restores that head on the same task.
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
	if strings.Contains(second.EntryTask, reviewround.CommitLabel) ||
		strings.Contains(second.EntryTask, reviewround.AnotherAgentsSentence(stepCommitX)) {
		t.Errorf("the testing step received review history: %s", second.EntryTask)
	}
	mustTake(t, "stop the testing task", apply("stop-testing", ownersStop(t, root, "a")))
	give(3, plan.TypeReview)
	reportsAtEntry(t, pool, engine, "impl-3", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
	third := roleRowOf(t, pool, engine, key, "critic")
	if third.ReviewedHead != stepCommitX || !strings.HasSuffix(third.EntryTask, reviewround.CommitSentence(stepCommitX)) {
		t.Fatalf("changing the same agent back to review lost its earlier history: %+v", third)
	}
}

// Ownership changes while the role is testing must clear the own-head projection, not another
// agent's history. Changing back to review must never present the earlier agent's head as its own.
func TestAPlanRolesAgentChangeWhileTestingCannotInheritReviewHistory(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	key, generation := root.Key, root.Generation
	give := func(version int, typ plan.Type, agent string) {
		given := ownersPlan(t, key, generation, version, givenTask(t, "Build and check.", "implementer", "critic:"+agent))
		given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: typ, Prompt: "Check."}}
		mustTake(t, "the role version", applyFacts(t, pool, engine)(planID(key, generation, version), given))
	}
	give(1, plan.TypeReview, "one")
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	reportsAtEntry(t, pool, engine, "impl-one", key, generation, claim.RoleImplementer, "", stepCommitW, 0)
	first := roleRowOf(t, pool, engine, key, "critic")
	reportsAtEntry(t, pool, engine, "review-one", key, generation, "critic", "fail", stepCommitX, first.Entry)
	mustTake(t, "stop one", applyFacts(t, pool, engine)("stop-one", ownersStop(t, root, "a")))
	give(2, plan.TypeTesting, "two")
	reportsAtEntry(t, pool, engine, "impl-two", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
	testing := roleRowOf(t, pool, engine, key, "critic")
	if testing.ReviewedHead != "" {
		t.Fatalf("the testing agent retained another agent's reviewed head: %+v", testing)
	}
	if strings.Contains(testing.EntryTask, reviewround.CommitLabel) ||
		strings.Contains(testing.EntryTask, reviewround.AnotherAgentsSentence(stepCommitX)) {
		t.Fatalf("the testing agent received a review sentence: %s", testing.EntryTask)
	}
	reportsAtEntry(t, pool, engine, "testing-two", key, generation, "critic", "fail", stepCommitY, testing.Entry)
	mustTake(t, "stop two", applyFacts(t, pool, engine)("stop-two", ownersStop(t, root, "a")))
	give(3, plan.TypeReview, "two")
	reportsAtEntry(t, pool, engine, "impl-three", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
	reviewing := roleRowOf(t, pool, engine, key, "critic")
	if reviewing.ReviewedHead != "" || strings.Contains(reviewing.EntryTask, reviewround.CommitLabel) {
		t.Fatalf("changing the testing agent to review exposed another agent's history: %+v", reviewing)
	}
}
