package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/taskgraph"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const stopReplacementAttempt = "5d0c1c3e-6f1e-4a51-9f3a-2b8f4c7d9e10"

// stopReplacementPlacement is the placement Dispatch confirmed for a launch. The daemon binds a task's
// delivery only to a ready worker whose recorded repository and place match it (task_launch.go:500,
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

// checkStopReplacementDelivered readies the replacement's worker and reconciles once more, which binds the
// replacement's delivery to the ready worker (task_launch.go:550-573): only that delivery may reach it.
func checkStopReplacementDelivered(t *testing.T, w *workflowRuntime, r *issueRig, conn *fake.Conn, old store.SavedTaskLaunch,
	replaced dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) {
	t.Helper()
	next, found, err := w.bootStore.LatestTaskLaunch(t.Context(), custodyTestIssue, "build", stopReplacementAttempt)
	m, exists := r.sup.Machine(next.Claim)
	if err != nil || !found || next.ProcessGeneration == 0 || !exists {
		t.Fatalf("replacement launch %+v (found %t, claim found %t, %v) did not start", next, found, exists, err)
	}
	got := conn
	if next.Claim != old.Claim {
		got = fake.NewConn()
		r.conns.Register(next.Claim, got)
	}
	r.sayReady(next.Claim, m)
	if err := w.launchSelectedTask(t.Context(), replaced, slot); err != nil {
		t.Fatalf("bind the replacement's delivery to its ready worker: %v", err)
	}
	testwait.Returns(t, "the replacement's delivery to reach its worker", m.Wait)
	for _, p := range append(conn.Prompts(), got.Prompts()...) {
		if p.DeliveryID == old.BindingID {
			t.Fatalf("the stopped task's delivery %s reached a worker after its replacement", old.BindingID)
		}
	}
	if prompts := got.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != next.BindingID {
		t.Fatalf("replacement worker prompts = %+v, want the one delivery of binding %s", prompts, next.BindingID)
	}
}
