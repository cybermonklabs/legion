package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func checkStopReplacementControl(t *testing.T, w *workflowRuntime, r *issueRig, m *supervise.Machine, conn *fake.Conn, old store.SavedTaskLaunch) {
	t.Helper()
	if stopReplacementReleases(t, w, stopReplacementSnapshot(old.TeamRun, false)) {
		t.Fatal("the reconcile released a task whose issue no stop holds")
	}
	r.sayReady(old.Claim, m)
	testwait.Returns(t, "the unstopped task's delivery to reach its worker", m.Wait)
	if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != old.BindingID {
		t.Fatalf("unstopped worker prompts = %+v, want the one delivery of binding %s", prompts, old.BindingID)
	}
}

func checkStopReplacementStopped(t *testing.T, w *workflowRuntime, r *issueRig, m *supervise.Machine, conn *fake.Conn, old store.SavedTaskLaunch, slot dispatch.WorkflowTaskSlot) {
	t.Helper()
	ctx, pool := t.Context(), w.bootStore.Pool()
	if _, err := pool.Exec(ctx, `update issues set stopped_by = $1 where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	if !stopReplacementReleases(t, w, stopReplacementSnapshot(old.TeamRun, false)) {
		t.Fatal("the reconcile did not release the task of the stopped issue")
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := w.releaseSelectedTask(ctx, stopReplacementSnapshot(old.TeamRun, false), slot); err != nil {
		t.Fatalf("release the stopped task: %v", err)
	}
	if p := m.Claim().Pending; p != nil && p.TaskLaunch != nil && *p.TaskLaunch == old.TaskLaunch {
		t.Fatalf("the stopped task's delivery %+v is still pending after its release", p)
	}
	replaced, next, spawns := stopReplacementSnapshot(old.TeamRun, true), slot, len(r.rt.CallsOf("Spawn"))
	next.Attempt = stopReplacementAttempt
	if err := w.launchSelectedTask(ctx, replaced, next); err != nil || len(r.rt.CallsOf("Spawn")) != spawns {
		t.Fatalf("the replacement launched while its issue was stopped: %v, %d spawns before, %d after", err, spawns, len(r.rt.CallsOf("Spawn")))
	}
	if _, err := pool.Exec(ctx, `update issues set stopped_by = '' where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	if err := w.launchSelectedTask(ctx, replaced, next); err != nil {
		t.Fatalf("launch the replacement after the issue resumed: %v", err)
	}
	checkStopReplacementDelivered(t, w, r, conn, old, replaced, next)
}
