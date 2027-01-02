//go:build e2e

package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

//nolint:paralleltest // startControllerInboundRigWithSetup owns the process environment through fixtureenv.Live.
func TestTheControllerTimerRunsWithoutAnAutomaticControllerMessageLive(t *testing.T) {
	// Task E (INFRA-9487): the Dispatch-backed rig, so the controller claim comes from edge authority with the
	// delivery gate on for Dispatch and the listener (plan v71 line 104), as in production.
	r := startControllerInboundRigWithSetup(t, controllerInboundScript, "TIMER", nil, func(r *controllerInboundRig) {
		r.cfg.ControllerWakeInterval = 30 * time.Second
	})
	controller := r.controller
	session := r.controllerSession()
	marker := "controller-timer-proof-" + randomSuffix(t)
	r.boardQuietBarrier(controller, session, marker+"-before")
	r.awaitInboundIdle(controller)
	before := controllerTicks(t, r.st.Pool())
	r.await("one real controller timer tick to commit", 45*time.Second, func() bool {
		return controllerTicks(t, r.st.Pool()) > before
	})
	r.boardQuietDrain(record.TickNotice)
	r.boardQuietBarrier(controller, session, marker+"-after")
	r.awaitInboundIdle(controller)
	if count := controllerTicks(t, r.st.Pool()) - before; count != 1 {
		t.Fatalf("controller timer applied %d new ticks, want one across the two barriers", count)
	}
	if r.standin.turnsHolding(marker+"-after") == 0 {
		t.Fatalf("the final addressed barrier %s did not reach the controller model", marker)
	}
	t.Logf("controller timer at a %s interval committed exactly one tick between two addressed barriers in %s", r.cfg.ControllerWakeInterval, session)
	r.boardQuietAssert(controller, session, record.TickNotice)
	for _, notice := range r.noticesFor(session, string(record.TickNotice)) {
		id := rigEventID(notice.data)
		if id == "" {
			t.Fatalf("restored timer notice at inbox sequence %d has no event ID", notice.seq)
		}
		// turnsHolding searches the encoded request body, where line endings are escaped.
		if count := r.standin.turnsHolding(`id: ` + id + `\n`); count == 0 {
			t.Fatalf("restored timer notice %s at inbox sequence %d was absent from the controller model requests", id, notice.seq)
		}
		t.Logf("restored timer notice %s at sequence %d reached the model in %s", id, notice.seq, session)
	}
	t.Logf("completed the timer notice audience check in controller %s", session)
}
