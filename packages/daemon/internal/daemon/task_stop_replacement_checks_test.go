package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func checkStopReplacementControl(t *testing.T, w *workflowRuntime, r *issueRig, m *supervise.Machine, old store.SavedTaskLaunch) {
	t.Helper()
	if stopReplacementReleases(t, w, stopReplacementSnapshot(old.TeamRun, false)) {
		t.Fatal("the reconcile released a task whose issue no stop holds")
	}
	r.sayReady(old.Claim, m)
	testwait.Returns(t, "the unstopped task's launch to settle", m.Wait)
	if session := m.Claim().Session; session == "" || !slices.Equal(sessionLaunches(t, w.bootStore, session), bindingsOf(old)) {
		t.Fatalf("the unstopped worker's session %q holds the launches %q, want the task's %s", session, sessionLaunches(t, w.bootStore, session), old.BindingID)
	}
}

func checkStopReplacementStopped(t *testing.T, w *workflowRuntime, r *issueRig, m *supervise.Machine, old store.SavedTaskLaunch, slot dispatch.WorkflowTaskSlot) {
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
	checkStopReplacementBound(t, w, r, old, replaced, next)
}
