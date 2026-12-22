package daemon

import (
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A signal's stop writes the fallback of a notice it could not deliver while it still holds the
// notice's words: a notice whose recipient did not take it, which the core holds in its bound and
// publishes again on its backoff, is written on its issue with its words and sent as one alert
// before the daemon exits, and the core holds it no more, so the restarted daemon writes nothing
// more for it. The recipient's role is held, but each publish of the notice is answered as the
// listener answers a role no live session holds (404 unclaimed), so Envoy keeps no copy of it.
//
// The control: a notice Envoy stored for a live session that has not taken it, whose words Envoy
// keeps, gets no fallback at the stop, nor from the restarted daemon while the test watches.
func TestAStopWritesTheFallbackOfANoticeItCouldNotDeliverWithItsWords(t *testing.T) {
	t.Parallel()
	r := newNoticeShutdownRig(t)
	refused, _ := r.issueAndRecipient("Volume warning no session takes")
	stored, _ := r.issueAndRecipientReading("Volume warning a silent session holds", false)
	issues := []string{refused, stored}
	first := r.front.armRefusing(issues, []string{refused})
	socket := takeHeldSocket(t, fmt.Sprintf("127.0.0.1:%d", r.cfg.Port))
	stopping := bootShutdownProcess(t, r.cfg, socket, r.github)
	for _, key := range issues {
		r.raise(stopping, key, "shutdown-pod")
	}
	testwait.Eventually(t, "the refused notice to be published and answered as no holder, and the stored one to be accepted", func() bool {
		rows, _ := r.standingNotices(refused)
		return r.committed(refused, "shutdown-pod") == 1 && r.processed(shutdownFactSource, refused) && rows == 1 &&
			len(first.observed(refused, false)) != 0 && len(first.observed(stored, true)) == 1
	})
	if bodies := r.messages(refused); len(bodies) != 0 {
		t.Fatalf("before the stop %s holds issue-page messages %q; want none: the core holds the notice in its bound", refused, bodies)
	}

	sent := stopping.signal(t, syscall.SIGTERM)
	stopping.awaitExit(t, sent)
	if stopping.result != nil {
		t.Fatalf("SIGTERM did not exit cleanly: %v", stopping.result)
	}
	if bodies := r.messages(refused); len(bodies) != 1 || !strings.Contains(bodies[0], shutdownWords(refused)) {
		t.Errorf("after the stop %s holds issue-page messages %q; want one with the notice's words", refused, bodies)
	}
	if alerts := shutdownAlertKeys(stopping, refused); len(alerts) != 1 {
		t.Errorf("the stopping daemon sent %d alerts for %s (%v); want one", len(alerts), refused, alerts)
	}
	if rows, _ := r.standingNotices(refused); rows != 0 {
		t.Errorf("after the stop %d of %s's notices stand; want none, so the next boot writes nothing more for it", rows, refused)
	}
	if bodies, alerts := r.messages(stored), shutdownAlertKeys(stopping, stored); len(bodies) != 0 || len(alerts) != 0 {
		t.Errorf("control: the notice Envoy stored for %s got issue-page messages %q and alerts %v at the stop; want none", stored, bodies, alerts)
	}

	r.front.arm(issues, nil, false)
	restarted := bootShutdownProcess(t, r.cfg, socket, r.github)
	// The restarted daemon's carrier sweeps every 100 ms (outboxSweep): three seconds give it thirty.
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) {
		if bodies, alerts := r.messages(refused), shutdownAlertKeys(restarted, refused); len(bodies) != 1 || len(alerts) != 0 {
			t.Fatalf("after the restart %s holds issue-page messages %q and the restarted daemon sent alerts %v; want the one message of the stop and no alert", refused, bodies, alerts)
		}
		if bodies, alerts := r.messages(stored), shutdownAlertKeys(restarted, stored); len(bodies) != 0 || len(alerts) != 0 {
			t.Fatalf("control: after the restart %s got issue-page messages %q and alerts %v; want none while Envoy keeps its copy", stored, bodies, alerts)
		}
		time.Sleep(200 * time.Millisecond)
	}
	r.controllerCanary("after")
	r.noControllerCopy(issues...)
}
