package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// An admitted issue keeps its pod until a person or the controller changes its status: no quiet
// period takes it. The rig's implementer ended its turn half an hour ago, past the ten minutes
// after which the daemon releases a pod no claim owns, and its session reported that nothing of
// its own runs. The daemon's pod passes run several times over it and the outbox drains, and the
// implementer is still idle in the same process, its claim not suspended, and the runtime was
// asked for no stop and no teardown, so a reminder its session armed still reaches it.
func TestAQuietPodOfAnAdmittedIssueKeepsItsWorkerAndItsPod(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	before := rig.machine.Claim()
	rig.w.idleTick = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	rig.w.tickIdle(ctx)
	rig.drain(t)

	if got := rig.machine.Claim(); got.State != supervise.StateIdle || got.Locator == nil || *got.Locator != *before.Locator {
		t.Fatalf("the quiet implementer is %s by %q at %+v, want it idle in its process %+v", got.State, got.SuspendedBy, got.Locator, before.Locator)
	}
	var state string
	if err := rig.pool.QueryRow(context.Background(), `select state from claims where token = $1`, string(rig.token)).Scan(&state); err != nil {
		t.Fatalf("read the implementer's stored state: %v", err)
	}
	if state != string(supervise.StateIdle) {
		t.Fatalf("the store holds the implementer %s, want idle", state)
	}
	if stops := rig.rt.CallsOf("Suspend"); len(stops) != 0 {
		t.Fatalf("the runtime was asked to stop %d processes, want none: %+v", len(stops), stops)
	}
	if teardowns := rig.rt.teardownsAsked(); len(teardowns) != 0 {
		t.Fatalf("the runtime was asked for the teardowns %v, want none: the pod stays while its issue is admitted", teardowns)
	}
}
