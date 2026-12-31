package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAChildsOwnTaskEventStartsNoWorkerWhileItsRootClosedAsDoneLingers drives the window that INFRA-10020's
// architect asked about. The root closed as done and lingers. The child still holds its slot: admission
// releases it only at its next pass, and the root's done only owes that pass, which runs as a fact of its own
// (admit's oweWritten and OwedPass). Two Dispatch events of the child itself then reach applyTaskSnapshot. The
// first makes the child's task ready, and the daemon takes it. The second holds the taken attempt ready to
// launch. No worker may start: its claim would name the root's tree, whose work ended with the root's done,
// and claimWorkEnded refuses it every token. The launch is held with no failure charged, the worker's claim
// stays queued, and the error makes the task queue read the issue again.
func TestAChildsOwnTaskEventStartsNoWorkerWhileItsRootClosedAsDoneLingers(t *testing.T) {
	t.Parallel()
	until := time.Now().Add(time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: secondDeathRepo, DefaultBranch: "main", GitHubRepo: secondDeathRepo, Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done",
		Rank: "U", LastDispatchSeq: 5, HandedOver: true, LingerUntil: &until}
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: secondDeathRepo, DefaultBranch: "main", GitHubRepo: secondDeathRepo, Project: "LEGION",
		Tree: root.Key, Parent: &parent, Title: "Child", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 3}
	r := newReadmitTaskRigOf(t, 2, root, child)
	r.snapshot.Plan = &dispatch.WorkflowPlan{ID: "plan", Generation: 1, Tasks: []dispatch.WorkflowTask{r.definition}}

	r.snapshot.Tasks = []dispatch.WorkflowTaskSlot{{ID: readmitTaskKey, Key: readmitTaskKey, Role: "implementer", Ready: true, ReadinessRevision: 1}}
	if err := r.w.applyTaskSnapshot(r.ctx, r.snapshot, nil, nil); err != nil {
		t.Fatalf("the child's event that makes its task ready: %v", err)
	}
	grants := r.board.granted()
	team, err := r.st.TaskTeamRun(r.ctx, child.Key)
	if len(grants) != 1 || err != nil || team == "" {
		t.Fatalf("the child's ready task took the attempts %v, team %q, %v; want one attempt taken", grants, team, err)
	}

	r.attempt = dispatch.WorkflowAttempt{ID: grants[0], TaskKey: readmitTaskKey, TeamRun: team, Current: true, Definition: r.definition}
	r.snapshot.Attempts = []dispatch.WorkflowAttempt{r.attempt}
	r.snapshot.Tasks = []dispatch.WorkflowTaskSlot{{ID: readmitTaskKey, Key: readmitTaskKey, Role: "implementer", TeamRun: team,
		Attempt: r.attempt.ID, LaunchReady: true, ReadinessRevision: 2}}
	earlier := movedTaskMark(r.rt)
	launchErr := r.w.applyTaskSnapshot(r.ctx, r.snapshot, nil, nil)
	worker := r.worker()
	testwait.Returns(t, "the worker's decisions in flight to end", worker.Wait)
	starts := movedTaskStarts(r.rt, earlier)
	c := worker.Claim()
	if len(starts) != 0 || !errors.Is(launchErr, errTaskLaunchHeld) || c.State != supervise.StateQueued ||
		c.Budgets.LaunchFailures != 0 || len(c.LaunchFailureTimes) != 0 {
		t.Fatalf("the child's launch event while its root lingers done answered %v and started %d workers in trees %v; the worker is %s in tree %s with %d launch failures charged; want the launch held, no start, and the worker queued with none charged",
			launchErr, len(starts), movedTaskTrees(starts), c.State, c.Tree, c.Budgets.LaunchFailures)
	}
}
