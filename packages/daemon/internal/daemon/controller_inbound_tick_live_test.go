//go:build e2e

package daemon

import (
	"os"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// taskESilenceTimerListenerEnv is Task E's production-intended setting for c-silence (INFRA-9487 plan v71 line 104):
// the controller delivery gate on for the listener. This driver starts no scratch Dispatch. The rig's
// provisionFeedReceipts creates ENVOY_CONTROLLER_FEED_RECEIPTS. CONTROLLER_INBOUND_DELIVERY_GATE=off is a diagnostic only.
func taskESilenceTimerListenerEnv(t *testing.T) []string {
	t.Helper()
	if os.Getenv("CONTROLLER_INBOUND_DELIVERY_GATE") == "off" {
		t.Log("production-intended settings: DISPATCH_CONTROLLER_DELIVERY_GATE=off (diagnostic) for the listener; no scratch Dispatch in this driver")
		return nil
	}
	t.Log("production-intended settings: DISPATCH_CONTROLLER_DELIVERY_GATE=on for the listener; no scratch Dispatch in this driver")
	return []string{"DISPATCH_CONTROLLER_DELIVERY_GATE=on"}
}

//nolint:paralleltest // startRig owns the process environment through fixtureenv.Live.
func TestTheControllerTimerRunsWithoutAnAutomaticControllerMessageLive(t *testing.T) {
	r := &controllerInboundRig{rig: startRig(t, rigOptions{script: "scripts/e2e/controller-inbound-rig.sh", model: rigModelStandin,
		listenerEnv: taskESilenceTimerListenerEnv(t)})}
	firstMessagePauseRuntime(t, r.rig)
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	r.cfg.ControllerWakeInterval = 30 * time.Second
	r.boot()
	controller := claim.ControllerToken(r.project)
	session := r.registered("controller-registration", controller)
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
