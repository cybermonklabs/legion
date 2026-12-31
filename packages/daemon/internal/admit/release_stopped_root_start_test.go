package admit

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The start the admission pass writes for the root architect a project release stopped, in place of a held start
// whose phase the issue left, is the bare restart that binds the generation the release stopped.
func TestAHeldStartOfAReleasedRootArchitectWhosePhaseTheIssueLeftBindsTheStoppedGeneration(t *testing.T) {
	t.Parallel()
	const root, generation = "LEGION-1010", 4
	pool := migratedPool(t)
	capFiller(t, pool, "LEGION-900", "LEGION-901")
	putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "the root " + root, Tree: root, Phase: phase.Planning, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: root, HandedOver: true, LastDispatchSeq: 1})
	seedLifecycle(t, pool, root)
	architect := putWorkerClaim(t, pool, root, root, claim.RoleArchitect, generation, supervise.StateQueued)
	markReleaseStopped(t, pool, architect)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), root, record.SuperviseRequest{Op: "start",
			Tree: root, Role: claim.RoleArchitect, Generation: 1, Phase: phase.Planning, Task: "Plan the change.",
			Entry: seededEntry}, fixedNow); err != nil {
			t.Fatalf("owe %s its architect's start through the workflow's own writer: %v", root, err)
		}
	})
	if owed := owedStarts(t, pool, root); len(owed) != 1 {
		t.Fatalf("fixture: the starts %s owes before the pass = %+v, want the one it wrote", root, owed)
	}
	held := issue(t, pool, root)
	held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Planning, Reason: record.HoldTaskStopped}
	putIssue(t, pool, held)
	tick(t, pool, quiet(t, 1), "tick")

	if owed := owedStarts(t, pool, root); len(owed) != 0 {
		t.Fatalf("the starts %s owes after the pass = %+v, want none: the pass ends a held start whose phase the issue left", root, owed)
	}
	want := record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect,
		Generation: issue(t, pool, root).GenerationOf("start", claim.RoleArchitect), RuleResume: true, ReleaseGeneration: generation}
	if starts := startRequests(t, pool, root); len(starts) != 1 || !reflect.DeepEqual(starts[0], want) {
		t.Fatalf("the starts of %s after the pass = %+v, want the one bare restart %+v, whose release generation is the stopped claim's generation %d",
			root, starts, want, generation)
	}
}
