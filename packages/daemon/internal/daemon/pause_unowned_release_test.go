package daemon

import (
	"context"
	"testing"
	"time"
)

func TestTheUnownedSweepKeepsThePodWhileTheProjectIsPaused(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.queuedArchitect(t)
	if _, err := rig.pool.Exec(context.Background(), `update claims
		set state = 'queued', locator = null,
			updated_at = now() - interval '30 minutes' where token = $1`, string(rig.token)); err != nil {
		t.Fatalf("end the rig's implementer's session: %v", err)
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
