package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const owArtifact = "plan-artifact-300"

const owReason = "the admission pass stopped the implementer's implementing phase, while these Dispatch children of LEGION-300 were open: LEGION-301 (todo)"

func owAdmission(t *testing.T, rule record.SlotRule) *Admission {
	t.Helper()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGate("").Steps(), Clock: func() time.Time { return fixedNow }, SlotRule: rule}, silent(), workflowtest.Core)
	admission := New(record.NewStore(), engine, 1, testProject, silent())
	admission.now = func() time.Time { return fixedNow }
	return admission
}

func owSeedWaiting(t *testing.T, pool *pgxpool.Pool) record.ChildrenWait {
	t.Helper()
	ctx, records := context.Background(), record.NewStore()
	waited := fixedNow.Add(-2 * time.Hour)
	inTx(t, pool, func(tx pgx.Tx) {
		version := record.PlanVersion{Issue: spParent, Generation: 1, Version: 1, ArtifactID: owArtifact, Source: record.PlanSourceOwner,
			GivenBy: architectClaim(t, spParent), GivenAt: waited.Add(-time.Hour)}
		tasks := []record.PlanTask{
			{Issue: spParent, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskRunning,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
			{Issue: spParent, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Do z.", Needs: []string{"a"}, Merges: true,
				State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: spParent, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: spParent, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
			{Issue: spParent, Generation: 1, Task: "z", Position: 1, Role: "implementer", AgentKey: "z", Type: "implementation"},
			{Issue: spParent, Generation: 1, Task: "z", Position: 2, Role: "tester", Type: "testing"},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", spParent, err)
		}
		owner := storedTaskID(t, tx, records, spParent, 1, "a")
		parent := record.Issue{Key: spParent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
			Title: spParent, Tree: spParent, Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress", Rank: spParent, HandedOver: true,
			ChildrenWait:     &record.ChildrenWait{Owner: owner, Start: phase.Implementing, Task: "Implement a.", Reason: owReason, Since: waited},
			ChildrenWaitedAt: &waited}
		if err := seedPut(ctx, tx, records, parent); err != nil {
			t.Fatalf("seed %s waiting: %v", spParent, err)
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: spParent, ArtifactID: "artifact-300", LatestVersion: 1, ApprovedVersion: new(1)}); err != nil {
			t.Fatalf("seed the design gate of %s: %v", spParent, err)
		}
	})
	seedLifecycle(t, pool, spParent)
	seedMirrorChild(t, pool, spChild, "todo", spParent)
	stored := issue(t, pool, spParent)
	if stored.Phase != phase.AwaitingChildren || stored.ChildrenWait == nil || stored.ChildrenWait.Owner.String() != "a" {
		t.Fatalf("the premise: %s = phase %s holding %+v, want awaiting_children holding the start of its task a", spParent, stored.Phase, stored.ChildrenWait)
	}
	return *stored.ChildrenWait
}

func owAddedTasks(t *testing.T) intake.PlanGiven {
	t.Helper()
	return intake.PlanGiven{Issue: spParent, Generation: 1, GivenBy: architectClaim(t, spParent), Plan: plan.Plan{ArtifactID: owArtifact, Version: 2,
		Tasks: []plan.Task{
			{ID: "a", Text: "Do a.", Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}},
			{ID: "b", Text: "Do b.", Steps: []plan.Step{{Role: "implementer", Key: "b"}}},
			{ID: "c", Text: "Do c.", Steps: []plan.Step{{Role: "implementer", Key: "c"}}},
			{ID: "z", Text: "Do z.", Needs: []string{"a", "b", "c"}, Merges: true,
				Steps: []plan.Step{{Role: "implementer", Key: "z"}, {Role: "tester"}}},
		}}}
}

func owStarts(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, start := range workerStartsOf(t, pool, spParent) {
		if start.Role != claim.RoleImplementer || start.Phase != phase.Implementing {
			t.Fatalf("a start of %s = %+v, want only the implementer's starts of implementing", spParent, start)
		}
		counts[start.PlanTask]++
	}
	return counts
}

func owSlots(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	held := 0
	for _, slot := range slots(t, pool) {
		if slot.Issue == spParent {
			held++
		}
	}
	return held
}

func owSameWait(got *record.ChildrenWait, want record.ChildrenWait) bool {
	return got != nil && got.Owner == want.Owner && got.Start == want.Start && got.Task == want.Task && got.Reason == want.Reason &&
		got.Since.Equal(want.Since)
}

func owTask(t *testing.T, pool *pgxpool.Pool, task string) record.PlanTask {
	t.Helper()
	row, ok := storedPlanAt(t, pool, spParent, 1).TaskOf(task)
	if !ok {
		t.Fatalf("the plan of %s holds no task %s", spParent, task)
	}
	return row
}

func owKept(t *testing.T, pool *pgxpool.Pool, rule record.SlotRule, at phase.Phase) int {
	t.Helper()
	if rule.KeepsSlotAt(issue(t, pool, spParent), at) {
		return 1
	}
	return 0
}

func owAdmitted(t *testing.T, rule record.SlotRule) (*pgxpool.Pool, *Admission, record.ChildrenWait) {
	t.Helper()
	pool := migratedPool(t)
	admission := owAdmission(t, rule)
	wait := owSeedWaiting(t, pool)

	applyOwnersCall(t, pool, admission, "version-2", owAddedTasks(t))
	t.Run("admitted-aggregate", func(t *testing.T) {
		got := issue(t, pool, spParent)
		if got.Phase != phase.Implementing || !owSameWait(got.ChildrenWait, wait) {
			t.Fatalf("%s after version 2 = phase %s holding %+v, want implementing, where b and c put it, a's wait unchanged: %+v",
				spParent, got.Phase, got.ChildrenWait, wait)
		}
	})
	t.Run("admitted-starts", func(t *testing.T) {
		if starts := owStarts(t, pool); starts["a"] != 0 || starts["b"] != 1 || starts["c"] != 1 {
			t.Fatalf("the implementer's starts of each task of %s = %v, want one of b and one of c, and none of a, whose start the wait holds",
				spParent, starts)
		}
	})
	t.Run("admitted-slots", func(t *testing.T) {
		if held, want := owSlots(t, pool), owKept(t, pool, rule, phase.Implementing); held != want {
			t.Fatalf("the slots %s holds in implementing under %q = %d, want %d, the rule's, counted once", spParent, rule.Name, held, want)
		}
	})
	return pool, admission, wait
}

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
			Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)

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
