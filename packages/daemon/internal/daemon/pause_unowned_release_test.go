package daemon

import (
	"context"
	"testing"
	"time"
)

// The pod pass releases no pod while the project is paused (workflow.IdleHoldPaused). The rig's
// pod has no live claim, its implementer and its architect suspended by the daemon half an hour
// ago, so the pass would release it; with a pause open it queues nothing, and once the pause has
// ended the same pass queues the release, which is the control: the pause is what kept the pod.
func TestTheUnownedSweepKeepsThePodWhileTheProjectIsPaused(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.suspendedArchitect(t)
	// The rig's idle implementer, suspended in the store by the daemon half an hour ago: the pod
	// now has no live claim. It is not restored again (its machine is the rig's), so the supervisor
	// feeds one goroutine for the token, not two.
	if _, err := rig.pool.Exec(context.Background(), `update claims
		set state = 'suspended', suspended_by = 'daemon', locator = null,
			updated_at = now() - interval '30 minutes' where token = $1`, string(rig.token)); err != nil {
		t.Fatalf("suspend the rig's implementer: %v", err)
	}
	pause := openLegionPause(t, rig.pool, time.Now().UTC())
	if queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(context.Background()) }); len(queued) != 0 {
		t.Fatalf("the paused pass queued %v, want nothing: a pause starts no release", queued)
	}
	endLegionPause(t, rig.pool, pause, time.Now().UTC())
	if queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(context.Background()) }); len(queued) == 0 {
		t.Fatal("the pass after the pause queued nothing, want the release of the pod no claim owns")
	}
}
