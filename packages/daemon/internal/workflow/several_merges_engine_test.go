package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// independentMerges seeds a plan whose tasks a and b each merge by themselves: a stands at its merge
// and b at secondAt, and a needs c, done, so the plan records its needs and the hold of a plan's
// unrecorded needs (record.NeedsUnrecorded) does not hold it.
func independentMerges(t *testing.T, pool *pgxpool.Pool, secondAt record.TaskPlace) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskDone,
			place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		planTask{id: "a", steps: []string{"implementer", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"implementer", "reviewer", "architect"}, needs: []string{"c"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}},
		planTask{id: "b", steps: []string{"implementer", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"implementer-2", "reviewer-2", "architect"}, state: record.TaskRunning, place: secondAt})
	branch := claim.IssueBranch(root.Key)
	seedTaskBranch(t, pool, root.Key, "a", branch)
	seedTaskBranch(t, pool, root.Key, "b", branch+".b")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45,
		Branch: branch + ".b", Base: "main", HeadSHA: "head-b", Failing: []string{}})
	return root
}

// applyLiveMerge acts on a seeded running plan, not a plan requiring reconstruction at boot.
// The current boot's singleton line cannot supply a run for two tasks at their merge places.
func applyLiveMerge(t *testing.T, pool *pgxpool.Pool, engine *Engine) func(string, intake.Fact) intake.Result {
	t.Helper()
	return func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", id, fact, engine, admissionStub{})
		if err != nil {
			t.Fatalf("apply merge %s: %v", id, err)
		}
		return result
	}
}

// A merge before the last ends its task and not the issue (D2), on GitHub's merge event: a and b
// each merge by themselves, a stands at its merge and b at its first step, and the merge of a's own
// pull request leaves a done, b running and the issue implementing, where b puts it; the same event
// sent again changes nothing. Its control is the merge that takes the issue into verifying.
func TestAMergeBeforeTheLastEndsItsTaskAndNotTheIssue(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := independentMerges(t, pool, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
	apply := applyLiveMerge(t, pool, noCheckEngine())
	merged := ownMergedFact()
	merged.MergedAt = stepClock
	mustTake(t, "the merge of a's pull request", apply("merged-a", merged))
	if a := mergeTaskState(t, pool, root, "a"); a != record.TaskDone {
		t.Fatalf("a stands %q after its merge, want done while b still works", a)
	}
	if b := mergeTaskState(t, pool, root, "b"); b != record.TaskRunning {
		t.Fatalf("b stands %q after a's merge, want running", b)
	}
	stillOpen(t, pool, root.Key, phase.Implementing, "a's early merge")
	_ = apply("merged-a-again", merged)
	stillOpen(t, pool, root.Key, phase.Implementing, "redelivery of a's early merge")
	if a := mergeTaskState(t, pool, root, "a"); a != record.TaskDone {
		t.Fatalf("redelivering a's merge changed its task to %q", a)
	}
}
