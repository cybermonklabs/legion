package daemon

import (
	"testing"
	"time"
)

// Use a clock distinct from the wall clock so the test catches a close read stamped on the
// outbox's scheduling clock rather than the workflow clock.
func TestTheEngineAndTheOutboxReadTheDaemonsOneClock(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	held := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	w := bootedTickWorkflowOn(t, pool, func() time.Time { return held })
	runner := w.newOutbox(nil, nil, nil, nil, false)
	if wall := time.Now().UTC(); wall.Sub(held) < 30*time.Minute {
		t.Fatalf("the wall clock reads %s, within half an hour of the held %s: the check could not tell the two apart", wall, held)
	}
	if got := w.engine.Now(); !got.Equal(held) {
		t.Fatalf("the engine's clock reads %s, want the daemon's one clock at %s", got, held)
	}
	if got := runner.closeReadStartedAt(); !got.Equal(held) {
		t.Fatalf("the outbox's clock, which stamps when a read of the checks began, reads %s, want the daemon's one clock at %s", got, held)
	}
}
