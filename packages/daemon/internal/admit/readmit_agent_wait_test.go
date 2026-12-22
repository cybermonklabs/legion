package admit

import (
	"io"
	"log/slog"
	"strings"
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

// An orphan admitted again carries its run to its new generation (record.Store.CarryPlan,
// carried), and a task of that run whose step waited for its agent still starts, once, telling its
// worker what its start kept: b's tester step waited for its agent at generation 1, keeping a's
// report (record.WaitedStart), and the hand-over that admits the orphan again leaves no step of the
// new generation on that agent. After the hand-over and the admission pass it owes, b's tester has
// started once at generation 2, and its task carries the report b's start kept.
func TestAReadmittedOrphansTaskThatWaitedForItsAgentStartsOnceWithItsKeptReport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child, repo, artifact = "LEGION-208", "LEGION-209", "acme/widgets", "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26"
	const kept = "The widget builds at 5c0ffee5 and its unit tests pass; the tester should run the integration suite."
	// The hand-over row stands only once the root's linger has ended: the linger's expiry writes it
	// (workflow's lingerExpired).
	until := fixedNow.Add(-time.Minute)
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
		{Issue: child, Repo: repo, Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head-a", Generation: 30, Snapshot: "a-settled", State: record.PullRequestOpen},
		{Issue: child, Repo: repo, Number: 43, Branch: "legion/LEGION-209.b", HeadSHA: "head-b", Generation: 40, Snapshot: "b-settled", State: record.PullRequestOpen},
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
			pr.Run = &record.HeadRun{Anchor: record.Judgement{HeadSHA: pr.HeadSHA}}
			if err := records.PutPullRequest(ctx, tx, pr, record.PullRequestWritePut); err != nil {
				t.Fatal(err)
			}
		}
		since := fixedNow.Add(-10 * time.Minute)
		if err := records.SetStepWait(ctx, tx, child, 1, "b", record.StepWaitAgent, &since); err != nil {
			t.Fatal(err)
		}
		if err := records.KeepWaitedStart(ctx, tx, child, 1, "b", record.WaitedStart{StepWaitFrom: phase.Implementing, StartReport: kept}); err != nil {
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
		t.Fatalf("handed-over child = %s generation %d, want its own tree at generation 2", got.Tree, got.Generation)
	}
	var starts []record.SuperviseRequest
	for _, e := range effects(t, pool) {
		if start, ok := e.payload.(record.SuperviseRequest); ok && e.issue == child && start.Op == "start" && start.PlanTask == "b" {
			starts = append(starts, start)
		}
	}
	if len(starts) != 1 {
		t.Fatalf("task b of re-admitted orphan %s started %d times: %+v; want once", child, len(starts), starts)
	}
	if start := starts[0]; start.Generation != 2 || start.Phase != phase.Testing || !strings.Contains(start.Task, kept) {
		t.Fatalf("task b of re-admitted orphan %s started at generation %d in %q with task %q; want generation 2 in testing, telling the report its start kept, %q",
			child, start.Generation, start.Phase, start.Task, kept)
	}
}
