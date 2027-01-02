package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	podUpdateContract = 46
	staleContract     = podUpdateContract
	refreshContract   = podUpdateContract + 1
)

func refreshParked(t *testing.T) (*harness, WakeWaiting) {
	t.Helper()
	return refreshParkedAt(t, wakeRate, StateReady)
}

func refreshParkedIdle(t *testing.T) (*harness, WakeWaiting) {
	t.Helper()
	return refreshParkedAt(t, wakeRate, StateIdle)
}

const refreshWakeRate = 2 * wakeRate

func refreshParkedAt(t *testing.T, rate int, state ClaimState) (*harness, WakeWaiting) {
	t.Helper()
	h := pacedHarness(t, rate)
	h.reach(state)

	h.observe(runtime.StaleAddress)

	waiting := h.wantWaitingWake(WakeLaunch)
	if got := h.claim(); got.State != state || got.Locator == nil {
		t.Fatalf("the claim whose refresh waits is %s recording %+v, want %s recording the process it still runs",
			got.State, got.Locator, state)
	}
	return h, waiting
}

func (h *harness) wantRetryRunsUnderTheLanesKind(which string) {
	h.t.Helper()
	queueAhead(h, 4)
	h.advance(testProbe)

	h.wantWaitingWake(WakeLaunch)
	h.wantStarts(h.token, 1)

	h.advanceToTurn(h.m)

	h.wantStarts(h.token, 2)
	if got := h.store.load(h.token).PluginRelaunchFor; got != refreshContract {
		h.t.Fatalf("the claim stored after %s is marked for %d, want %d: the retry is the relaunch this lane owed",
			which, got, refreshContract)
	}
	if lines := h.logs.lines(WakeRanMessage, "claim="+string(h.token), "kind=plugin-refresh"); len(lines) != 2 {
		h.t.Fatalf("logged %v, want the lane's own line from the turn whose write failed and from the turn of %s", lines, which)
	}
	if lines := h.logs.lines(WakeRanMessage, "claim="+string(h.token), "kind=launch"); len(lines) != 1 {
		h.t.Fatalf("logged %v, want the one launch-kind wake of this claim, its own first launch in the walk to idle: every wake of it since is this lane's", lines)
	}
}

func refreshRetryArmed(t *testing.T) (*harness, runtime.Locator) {
	t.Helper()
	h, waiting := refreshParkedIdle(t)
	stale := h.locator()
	h.store.fail("PutClaim", errBoom)

	h.advance(waiting.At.Sub(h.clock.Now()))

	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the launch whose write failed left the claim %s recording %+v, want %s recording no process",
			c.State, c.Locator, StateLaunching)
	}
	if _, ok := h.m.timers[TimerRelaunch]; !ok {
		t.Fatalf("the launch whose write failed armed %v, want its retry on the probe interval", h.m.timers)
	}
	h.store.fail("PutClaim", nil)
	return h, stale
}
