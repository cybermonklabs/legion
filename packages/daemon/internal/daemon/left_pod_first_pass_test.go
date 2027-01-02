package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestALeftPodIsClosedOnTheFirstIdlePass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newLeftPodRig(t, false)
	parkChild(t, rig)
	rig.drain(t)
	leftPodGone(rig)
	const pod = "rebuilt-child-pod"
	resumeLeftPlannerInPod(t, rig, pod)
	turnAt := turnedBeforeQuiet(t, rig)
	if _, err := rig.pool.Exec(ctx, `update claims set updated_at = now() where issue = $1`, rig.issue.Key); err != nil {
		t.Fatalf("record a claim write just now: %v", err)
	}
	if queued := rig.queuedBy(t, func() { rig.w.idlePass(ctx) }); !slices.Equal(queued, []string{"supervise:end_session", "issue_suspend"}) {
		t.Fatalf("the first idle pass over the pod of an issue that left the workflow queued %v, want the close's stop and suspension: "+
			"nothing replaces the quiet period", queued)
	}
	requireLeftCloseFence(t, rig, "supervise", "end_session", pod, turnAt)
	requireLeftCloseFence(t, rig, "issue_suspend", "", pod, turnAt)
	rig.drain(t)
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue", "SuspendIssue"}) {
		t.Fatalf("teardowns asked = %v, want the park's and then the first idle pass's close", asked)
	}
	if suspended := rig.rt.authorizedTeardowns(); suspended != 2 {
		t.Fatalf("Sandbox teardowns the store authorized = %d, want the park's and the first idle pass's close", suspended)
	}
	if got := rig.storedClaim(t, rig.token); got.State != supervise.StateQueued || got.Session != "ses-planner" || got.Locator != nil {
		t.Fatalf("the stored planner after the close = %s, session %q, locator %+v; want it queued with its session kept and no process",
			got.State, got.Session, got.Locator)
	}
	if left := rig.rows(t); len(left) != 0 {
		t.Fatalf("rows left after the first idle pass's close = %v, want none", left)
	}
}
