package daemon

import (
	"context"
	"slices"
	"testing"
)

func TestALeftPodIsClosedOnTheFirstIdlePass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newLeftPodRig(t, false)
	parkChild(t, rig)
	rig.drain(t)
	leftPodGone(rig)
	resumeAsOperator(t, rig)
	if _, err := rig.pool.Exec(ctx, `update claims set updated_at = now() where issue = $1`, rig.issue.Key); err != nil {
		t.Fatalf("record a claim write just now: %v", err)
	}
	if queued := rig.queuedBy(t, func() { rig.w.idlePass(ctx) }); !slices.Equal(queued, []string{"supervise:end_session", "issue_suspend"}) {
		t.Fatalf("the first idle pass over the pod of an issue that left the workflow queued %v, want the close's stop and suspension: "+
			"nothing replaces the quiet period", queued)
	}
}
