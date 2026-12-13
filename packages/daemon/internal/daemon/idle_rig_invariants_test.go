package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestALeftChildCloseChecksTheWorkspaceBeforeStoppingItsRole(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, false)
	ctx := context.Background()
	parked := rig.issue
	parked.Phase, parked.Status, parked.DispatchStatus = phase.Done, "backlog", "backlog"
	putOutboxIssue(t, rig.pool, rig.issues, parked)
	rig.issue = parked

	var checks int
	var atCheck supervise.Claim
	rig.rt.OnWorkspaceWork(func() {
		checks++
		atCheck = rig.machine.Claim()
	})

	if got := rig.queuedBy(t, func() { rig.w.closeLeftPods(ctx) }); len(got) != 1 || got[0] != "issue_bundle" {
		t.Fatalf("queued rows = %v, want only the workspace check before the close's stops", got)
	}
	rig.drain(t)

	if checks != 1 {
		t.Fatalf("the close read the workspace %d times, want exactly once", checks)
	}
	if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 1 || reads[0].Token != rig.token {
		t.Fatalf("workspace reads = %+v, want one through the live planner %s", reads, rig.token)
	}
	if atCheck.State == supervise.StateSuspended || atCheck.Locator == nil {
		t.Fatalf("at the check the claim was %s by %q with locator %v; want its role process still running",
			atCheck.State, atCheck.SuspendedBy, atCheck.Locator)
	}
	if got := rig.machine.Claim(); got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByDaemon {
		t.Fatalf("after the close the claim = %s by %s, want the workflow's suspension", got.State, got.SuspendedBy)
	}
	if rig.declined(t) {
		t.Fatal("the close of a clean workspace recorded a decline")
	}
}
