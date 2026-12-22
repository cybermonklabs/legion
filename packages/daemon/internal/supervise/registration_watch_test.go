package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// wantWatch fails unless the machine publishes the registration deadline of the claim's current
// process due at due, with the launch-failure limit of the harness's own policy.
func wantWatch(t *testing.T, h *harness, due time.Time) {
	t.Helper()
	watch, watching := h.m.RegistrationWatch()
	want := RegistrationWatch{Claim: h.token, Incarnation: h.locator().Incarnation, Deadline: due,
		LaunchFailureLimit: testLimits().LaunchFailures}
	if !watching || watch != want {
		t.Fatalf("the machine publishes the registration watch %+v (armed %t), want %+v", watch, watching, want)
	}
}

// wantNoWatch fails unless the machine publishes no registration deadline at all.
func wantNoWatch(t *testing.T, h *harness, why string) {
	t.Helper()
	if watch, watching := h.m.RegistrationWatch(); watching {
		t.Fatalf("the machine publishes the registration watch %+v %s, want none", watch, why)
	}
}

// The registration deadline a machine publishes is the one it fires: from the launch, the base
// bound with the runtime's provisioning bound beside it while the claim is launching; from the
// shim's first hello, the base bound alone; from the agent's registration, the base bound again,
// which its ready must beat; and none once the agent is ready. Each names the process the deadline
// watches by its incarnation, and the launch-failure limit of the machine's own policy.
//
// The control: publish without the watch, and each of this file's tests fails at its first read
// of an armed watch (here the one after the launch).
func TestTheRegistrationWatchFollowsTheDeadlineFromTheLaunchToTheReady(t *testing.T) {
	h := newBareHarness(t)
	h.rt.ProvisionGrace = 10 * testBoot
	h.start(queuedClaim())
	wantNoWatch(t, h, "before any launch")

	launched := h.clock.Now()
	h.launch()
	wantWatch(t, h, launched.Add(deadline+10*testBoot))

	h.advance(2 * testBoot)
	helloed := h.clock.Now()
	h.connect()
	h.wantState(StateShimConnected)
	wantWatch(t, h, helloed.Add(deadline))

	h.advance(testBoot)
	registered := h.clock.Now()
	h.register()
	h.wantState(StateRegistered)
	wantWatch(t, h, registered.Add(deadline))

	h.ready()
	wantNoWatch(t, h, "once the agent said it is ready")
}

// The deadline that retires a process that never registered relaunches the claim, and the watch
// the machine publishes then is the new process's: its incarnation, and a deadline counted from
// the relaunch. The relaunch charged one launch failure, which the claim records.
func TestTheRegistrationWatchOfARelaunchNamesTheNewProcess(t *testing.T) {
	h := newBareHarness(t)
	h.start(queuedClaim())
	h.launch()
	first := h.locator()

	h.advance(deadline)
	h.wantCalls("Spawn", 2)
	h.wantState(StateLaunching)
	if h.locator().Incarnation == first.Incarnation {
		t.Fatalf("the relaunch kept the incarnation %s, want a new process", first.Incarnation)
	}
	h.wantBudgets(Budgets{LaunchFailures: 1})
	wantWatch(t, h, h.clock.Now().Add(deadline))
}

// A relaunch that waits in the wake pacing replaces a process whose registration deadline the
// park took off (waitOnMachine), so no watch is published while it waits, though the claim still
// records the process it will replace.
func TestNoRegistrationWatchIsPublishedWhileTheRelaunchWaitsInThePacing(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	h.reach(StateRegistered)
	wantWatch(t, h, h.clock.Now().Add(deadline))

	queueAhead(h, 1)
	h.observe(runtime.Gone)
	h.wantWaitingWake(WakeLaunch)
	if h.claim().Locator == nil {
		t.Fatal("the parked relaunch left the claim with no process recorded: this row proves nothing of a watch over one")
	}
	wantNoWatch(t, h, "while the relaunch waits in the pacing")
}
