package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestEveryGenerationAdvanceClearsTheChildWaitOwner(t *testing.T) {
	t.Parallel()
	t.Run("re-admission of a carried hand-over", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pool := migratedPool(t)
		admission := newAdmission(t, 1, silent())
		engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
		const root, child, grandchild, artifact = "LEGION-208", "LEGION-209", "LEGION-210", "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26"
		until, waited := fixedNow.Add(-time.Minute), fixedNow.Add(-2*time.Hour)
		parent := root
		version := record.PlanVersion{Issue: child, Generation: 1, Version: 2, ArtifactID: "artifact-plan-209", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-208-architect", GivenAt: fixedNow.Add(-3 * time.Hour)}
		task := record.PlanTask{Issue: child, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
		steps := []record.PlanStep{
			{Issue: child, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: child, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
		}
		inTx(t, pool, func(tx pgx.Tx) {
			records := record.NewStore()
			for _, put := range []error{
				records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps),
				seedPut(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
					Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
				seedPut(ctx, tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
					Project: testProject, Title: child, Parent: &parent, Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress", Rank: "B",
					LastDispatchSeq: 1, ChildrenWait: &record.ChildrenWait{Start: phase.Reviewing, Task: "Review the widget.", Reason: "a child is open",
						Since: waited}, ChildrenWaitedAt: &waited}),
				records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 2, ApprovedVersion: new(2)}),
				records.PutPullRequest(ctx, tx, record.PullRequest{Issue: child, Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-209",
					HeadSHA: "head-42", Generation: 1, State: record.PullRequestOpen}),
				records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
			} {
				if put != nil {
					t.Fatalf("seed: %v", put)
				}
			}
		})
		seedMirrorChild(t, pool, grandchild, "todo", child)
		before := issue(t, pool, child)
		if old := before.ChildrenWait; old == nil || old.Owner.String() != "a" || old.Owner.Generation() != 1 {
			t.Fatalf("the premise: %s holds %+v, want the wait of its task a at generation 1", child, old)
		}

		apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, engine)

		got := issue(t, pool, child)
		if got.Tree != child || got.Generation != 2 {
			t.Fatalf("the handed-over child = tree %s at generation %d, want its own tree at generation 2: the fixture must be a carried hand-over",
				got.Tree, got.Generation)
		}
		if wait := got.ChildrenWait; wait != nil && (wait.Owner.Generation() != got.Generation || wait.Since.Equal(waited) ||
			wait.Reason == before.ChildrenWait.Reason) {
			t.Fatalf("%s at generation %d holds %+v, want no wait carried from generation 1 (%+v): its owner and all go with the generation",
				child, got.Generation, wait, before.ChildrenWait)
		}
	})
}
