package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const stopReplacementAttempt = "5d0c1c3e-6f1e-4a51-9f3a-2b8f4c7d9e10"

// stopReplacementPlacement is the placement Dispatch confirmed for a launch. The daemon binds a
// launch only to a ready worker whose recorded repository and place match it (task_launch.go:500,
// taskSessionPlacementMatches), so the worker's spec names that repository, as the daemon's specs do.
var stopReplacementPlacement = report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: "acme/widgets"}

type stopReplacementSpecs struct{}

func (stopReplacementSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := (outboxSpecs{}).SpawnSpec(ctx, c)
	if launch, found := taskLaunchFrom(ctx); found && err == nil {
		spec.Repository, err = ghrepo.Parse("the confirmed task placement", launch.Placement.Repository)
	}
	return spec, err
}

type stopReplacementClient struct{ taskReleaseTestClient }

func (c *stopReplacementClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if attempt == stopReplacementAttempt {
		attempt = custodyTestAttempt
	}
	return c.taskReleaseTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
}

func stopReplacementSnapshot(team string, replaced bool) dispatch.WorkflowSnapshot {
	task := dispatch.WorkflowTask{ID: "build", Role: "implementer"}
	s := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: team, Definition: task,
			Current: !replaced, Launches: []dispatch.WorkflowLaunch{{Number: 1, Placement: &stopReplacementPlacement}}}}}
	current := custodyTestAttempt
	if replaced {
		current = stopReplacementAttempt
		s.Attempts = append(s.Attempts, dispatch.WorkflowAttempt{ID: stopReplacementAttempt, TaskKey: "build", TeamRun: team,
			Definition: task, Current: true, Launches: []dispatch.WorkflowLaunch{{Number: 1, Placement: &stopReplacementPlacement}}})
	}
	s.Tasks = []dispatch.WorkflowTaskSlot{{Key: "build", TeamRun: team, Attempt: current, LaunchReady: true, ReadinessRevision: 6}}
	return s
}

// stopReplacementReleases decides the snapshot as applyTaskSnapshot does (readTaskIssueFacts, taskGraphInputs, then
// taskgraph.Decide).
func stopReplacementReleases(t *testing.T, w *workflowRuntime, snapshot dispatch.WorkflowSnapshot) bool {
	t.Helper()
	team, err := w.bootStore.TaskTeamRun(t.Context(), snapshot.Issue)
	if err != nil {
		t.Fatalf("read the issue's team: %v", err)
	}
	local, err := w.readTaskIssueFacts(t.Context(), snapshot, team)
	if err != nil {
		t.Fatalf("read the issue's local task facts: %v", err)
	}
	facts, _, _ := taskGraphInputs(snapshot, local, team, time.Now())
	return slices.ContainsFunc(taskgraph.Decide(facts), func(a taskgraph.Action) bool { return a.Kind == taskgraph.Release && a.Task == "build" })
}

// checkStopReplacementBound readies the replacement's worker and reconciles once more, which binds the
// replacement's launch to the ready worker (task_launch.go:550-573). The stopped task's launch has ended.
func checkStopReplacementBound(t *testing.T, w *workflowRuntime, r *issueRig, old store.SavedTaskLaunch,
	replaced dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) {
	t.Helper()
	next, found, err := w.bootStore.LatestTaskLaunch(t.Context(), custodyTestIssue, "build", stopReplacementAttempt)
	m, exists := r.sup.Machine(next.Claim)
	if err != nil || !found || next.ProcessGeneration == 0 || !exists {
		t.Fatalf("replacement launch %+v (found %t, claim found %t, %v) did not start", next, found, exists, err)
	}
	r.conns.Register(next.Claim, fake.NewConn())
	r.sayReady(next.Claim, m)
	if err := w.launchSelectedTask(t.Context(), replaced, slot); err != nil {
		t.Fatalf("bind the replacement's launch to its ready worker: %v", err)
	}
	testwait.Returns(t, "the replacement's launch to settle", m.Wait)
	next, found, err = w.bootStore.LatestTaskLaunch(t.Context(), custodyTestIssue, "build", stopReplacementAttempt)
	if err != nil || !found || next.Session == "" || next.Session != m.Claim().Session || next.EndedAt != nil {
		t.Fatalf("the replacement launched %+v (found %t, %v), want it bound to its ready worker's session %q", next, found, err, m.Claim().Session)
	}
	stopped, err := w.bootStore.ReadTaskLaunch(t.Context(), old.TaskLaunch, old.TeamRun)
	if err != nil || stopped.EndedAt == nil || stopped.ProcessGeneration == next.ProcessGeneration && stopped.Claim == next.Claim {
		t.Fatalf("after its replacement the stopped task's launch is %+v (%v), want it ended and in no process of the replacement", stopped, err)
	}
}
