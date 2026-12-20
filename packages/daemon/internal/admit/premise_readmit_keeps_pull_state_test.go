package admit

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A re-admission that carries its plan keeps each task's own pull request in the state it was in,
// merged and closed as well as open (TestAReadmittedOrphanCarriesEachTasksPullRequest reads open
// ones): the copy's premise on EngineWrite.readmit, that a task whose pull request was open,
// merged or closed still has one of those three, the same one. LEGION-209, a handed-over child of
// a lingering root, runs task a, done, its pull request #42 merged, and task b, which needs a and
// merges, running at its first step, its pull request #43 closed. After the hand-over the child
// stands at generation 2, and each task's own pull request, read at that generation, is the same
// row in the same state.
func TestPremiseAReadmittedOrphanKeepsEachTasksPullRequestState(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child, repo, artifact = "LEGION-208", "LEGION-209", "acme/widgets", "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26"
	until := fixedNow.Add(time.Hour)
	parent := root
	version := record.PlanVersion{Issue: child, Generation: 1, Version: 1, ArtifactID: "artifact-plan-209", Source: record.PlanSourceOwner,
		GivenBy: "legion-legion-legion-208-architect", GivenAt: fixedNow.Add(-time.Hour)}
	tasks := []record.PlanTask{
		{Issue: child, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting},
		{Issue: child, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a"}, Merges: true, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: child, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: child, Generation: 1, Task: "b", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
	}
	pulls := []record.PullRequest{
		{Issue: child, Repo: repo, Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head-a", MergeSHA: "merge-a", MergedAt: fixedNow.Add(-time.Minute),
			State: record.PullRequestMerged},
		{Issue: child, Repo: repo, Number: 43, Branch: "legion/LEGION-209.b", HeadSHA: "head-b", State: record.PullRequestClosed},
	}
	inTx(t, pool, func(tx pgx.Tx) {
		for _, err := range []error{
			seedPut(ctx, tx, records, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
				Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: child, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
				Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "B", LastDispatchSeq: 1}),
			records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 2, ApprovedVersion: new(2)}),
			records.PutPlan(ctx, tx, version, tasks, steps),
			records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		for i, pr := range pulls {
			id := tasks[i].Task
			if branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, child, 1, id)); err != nil || branch != pr.Branch {
				t.Fatalf("give task %s branch %q: %v; want %q", id, branch, err, pr.Branch)
			}
			state := record.TaskRunning
			if i == 0 {
				state = record.TaskDone
			}
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, child, 1, id), first, state); err != nil {
				t.Fatal(err)
			}
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				t.Fatal(err)
			}
		}
		if err := records.SetStepWait(ctx, tx, child, 1, "b", record.StepWaitNone, nil); err != nil {
			t.Fatal(err)
		}
		stored, err := records.Issue(ctx, tx, child)
		if err != nil || stored == nil {
			t.Fatalf("read the child's seeded record: %+v, %v", stored, err)
		}
		if err := seedIssueAt(ctx, tx, records, *stored, phase.Testing); err != nil {
			t.Fatal(err)
		}
	})
	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.updated",
		Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
	if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 {
		t.Fatalf("handed-over child = %s generation %d, want its own tree at generation 2: this case proves nothing", got.Tree, got.Generation)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		for i, want := range []record.PullRequestState{record.PullRequestMerged, record.PullRequestClosed} {
			id := storedTaskID(t, tx, records, child, 2, tasks[i].Task)
			got, err := records.PullRequestRowOfTask(ctx, tx, id)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || got.Number != pulls[i].Number || got.State != want {
				t.Errorf("task %s's own pull request at generation 2 = %+v, want #%d %s, as it was before the re-admission", tasks[i].Task, got, pulls[i].Number, want)
			}
		}
	})
}
