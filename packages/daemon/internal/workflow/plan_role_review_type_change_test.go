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

func TestAPlanRoleChangedFromReviewToTestingReceivesNoReviewedCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		typ      plan.Type
		wantStep string
	}{
		{"testing", plan.TypeTesting, "critic/testing"},
		{"omitted type", "", "critic/"},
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
			give := func(version int, typ plan.Type) {
				given := ownersPlan(t, key, generation, version,
					givenTask(t, "Build the widget, then check it.", "implementer", "critic", "tester"))
				given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: typ, Prompt: "Check the change."}}
				mustTake(t, "plan", apply(planID(key, generation, version), given))
			}
			give(1, plan.TypeReview)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: root.Repo, Number: 42,
				Branch: claim.IssueBranch(key), HeadSHA: stepCommitX, Failing: []string{}})
			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
<<<<<<< HEAD
			reportsAtEntry(t, pool, engine, "impl-1", key, generation, claim.RoleImplementer, "", stepCommitX, 0)
			first := taskRoleRun(t, pool, engine, key, "a", "critic")
			mustTake(t, "the critic's failed review", apply("review-failed", reviewCompletionOfRun(key, first, stepCommitX, "fail")))
||||||| merged common ancestors
			reportsAtEntry(t, pool, engine, "impl-1", key, generation, claim.RoleImplementer, "", stepCommitW, 0)
			first := roleEntryRowOf(t, pool, engine, key, "critic")
			reportsAtEntry(t, pool, engine, "review-failed", key, generation, "critic", "fail", stepCommitX, first.Entry)
=======
			ownPullRequestAt(t, pool, key, stepCommitW)
			reportsAtEntry(t, pool, engine, "impl-1", key, generation, claim.RoleImplementer, "", stepCommitW, 0)
			first := roleEntryRowOf(t, pool, engine, key, "critic")
			reportsAtEntry(t, pool, engine, "review-failed", key, generation, "critic", "fail", stepCommitX, first.Entry)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			if got := rowNowOf(t, pool, key, "critic").ReviewedHead; got != stepCommitX {
				t.Fatalf("the review recorded %q, want %s", got, stepCommitX)
			}
			mustTake(t, "stop the review task", apply("stop-review", ownersStop(t, root, "a")))
			give(2, tc.typ)
			standing := planStandingOf(t, pool, engine, key, generation)
			if got := stepsOfTask(standing.plan, "a"); !slices.Contains(got, tc.wantStep) {
				t.Fatalf("the replacement plan's steps = %v, want %s", got, tc.wantStep)
			}
			ownPullRequestAt(t, pool, key, stepCommitY)
			reportsAtEntry(t, pool, engine, "impl-2", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
			second := roleEntryRowOf(t, pool, engine, key, "critic")
			if second.Entry <= first.Entry.Entry {
				t.Fatalf("the non-review step's entry = %d, want a new entry after %d", second.Entry, first.Entry.Entry)
			}
			if strings.Contains(second.EntryTask, reviewround.CommitLabel) ||
				strings.Contains(second.EntryTask, reviewround.AnotherAgentsSentence(stepCommitX)) {
				t.Errorf("the non-review step received review history: %s", second.EntryTask)
			}
			mustTake(t, "stop the non-review task", apply("stop-non-review", ownersStop(t, root, "a")))
			give(3, plan.TypeReview)
			reportsAtEntry(t, pool, engine, "impl-3", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
			third := roleEntryRowOf(t, pool, engine, key, "critic")
			if third.Entry <= second.Entry {
				t.Fatalf("the restored review step's entry = %d, want a new entry after %d", third.Entry, second.Entry)
			}
			if third.ReviewedHead != stepCommitX || !strings.HasSuffix(third.EntryTask, reviewedPartOf(stepCommitX)) {
				t.Fatalf("changing the same agent back to review lost its history at %s: %+v", stepCommitX, third)
			}
		})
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
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: root.Repo, Number: 42,
		Branch: claim.IssueBranch(key), HeadSHA: stepCommitX, Failing: []string{}})
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
<<<<<<< HEAD
	reportsAtEntry(t, pool, engine, "impl-one", key, generation, claim.RoleImplementer, "", stepCommitX, 0)
	first := taskRoleRun(t, pool, engine, key, "a", "critic")
	mustTake(t, "critic one's review", complete(t, pool, engine, "review-one", reviewCompletionOfRun(key, first, stepCommitX, "fail")))
||||||| merged common ancestors
	reportsAtEntry(t, pool, engine, "impl-one", key, generation, claim.RoleImplementer, "", stepCommitW, 0)
	first := roleEntryRowOf(t, pool, engine, key, "critic")
	reportsAtEntry(t, pool, engine, "review-one", key, generation, "critic", "fail", stepCommitX, first.Entry)
=======
	ownPullRequestAt(t, pool, key, stepCommitW)
	reportsAtEntry(t, pool, engine, "impl-one", key, generation, claim.RoleImplementer, "", stepCommitW, 0)
	first := roleEntryRowOf(t, pool, engine, key, "critic")
	reportsAtEntry(t, pool, engine, "review-one", key, generation, "critic", "fail", stepCommitX, first.Entry)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	mustTake(t, "stop one", applyFacts(t, pool, engine)("stop-one", ownersStop(t, root, "a")))
	give(2, plan.TypeTesting, "two")
	ownPullRequestAt(t, pool, key, stepCommitY)
	reportsAtEntry(t, pool, engine, "impl-two", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
	testing := roleEntryRowOf(t, pool, engine, key, "critic")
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
	reviewing := roleEntryRowOf(t, pool, engine, key, "critic")
	if reviewing.ReviewedHead != "" || strings.Contains(reviewing.EntryTask, reviewround.CommitLabel) {
		t.Fatalf("changing the testing agent to review exposed another agent's history: %+v", reviewing)
	}
}
