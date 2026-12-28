package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const stopReplacementAttempt = "5d0c1c3e-6f1e-4a51-9f3a-2b8f4c7d9e10"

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
			Current: !replaced, Launches: []dispatch.WorkflowLaunch{{Number: 1}}}}}
	current := custodyTestAttempt
	if replaced {
		current = stopReplacementAttempt
		s.Attempts = append(s.Attempts, dispatch.WorkflowAttempt{ID: stopReplacementAttempt, TaskKey: "build", TeamRun: team,
			Definition: task, Current: true, Launches: []dispatch.WorkflowLaunch{{Number: 1}}})
	}
	s.Tasks = []dispatch.WorkflowTaskSlot{{Key: "build", TeamRun: team, Attempt: current, LaunchReady: true, ReadinessRevision: 6}}
	return s
}

// stopReplacementReleases decides the snapshot as applyTaskSnapshot does (task_reconcile.go:1465-1495).
func stopReplacementReleases(t *testing.T, w *workflowRuntime, snapshot dispatch.WorkflowSnapshot) bool {
	t.Helper()
	local, err := w.readLocalTaskIssueFacts(t.Context(), snapshot.Issue)
	team, teamErr := w.bootStore.TaskTeamRun(t.Context(), snapshot.Issue)
	if err != nil || teamErr != nil {
		t.Fatalf("read the issue's local task facts: %v, %v", err, teamErr)
	}
	facts, _, _ := taskGraphInputs(snapshot, local, team, time.Now())
	return slices.ContainsFunc(taskgraph.Decide(facts), func(a taskgraph.Action) bool { return a.Kind == taskgraph.Release && a.Task == "build" })
}

// checkStopReplacementDelivered readies the replacement's worker: only the replacement's delivery may reach it.
func checkStopReplacementDelivered(t *testing.T, w *workflowRuntime, r *issueRig, conn *fake.Conn, old store.SavedTaskLaunch) {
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
