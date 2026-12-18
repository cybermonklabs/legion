package daemon

import (
	"testing"
	"time"
)

// The close counts a read of an issue's checks only where the read began after the issue's newest
// entry into verifying (record.CloseFacts' Entered). The engine stamps that entry on its clock
// (workflow.Engine.Now, Config.Clock), and the outbox stamps the moment a read began on its own
// (outbox.now, the ReadAt of the close read's fact). Both must be the daemon's one clock: on two
// clocks, a read that began before the entry on one could count after it on the other. The daemon
// opens its workflow on a clock held an hour behind the wall's and builds its outbox over that
// runtime (workflowRuntime.newOutbox), as attach does; the engine and the outbox each read the held
// moment, which the wall clock is not, so an outbox left on the wall clock fails here.
func TestTheEngineAndTheOutboxReadTheDaemonsOneClock(t *testing.T) {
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
	if got := runner.now().UTC(); !got.Equal(held) {
		t.Fatalf("the outbox's clock, which stamps when a read of the checks began, reads %s, want the daemon's one clock at %s", got, held)
	}
}
