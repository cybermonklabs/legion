package supervise

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// creepingClock is the harness's clock as a machine reads it: while creep is on, its time moves on
// a microsecond at each read, as a real clock moves between two reads of one decision; off, it is
// the harness's clock.
type creepingClock struct {
	*fakeClock
	creep atomic.Bool
}

func (c *creepingClock) Now() time.Time {
	if c.creep.Load() {
		c.setNow(c.fakeClock.Now().Add(time.Microsecond))
	}
	return c.fakeClock.Now()
}

// unansweredCall is a store call that ran out its deadline, which the claim-write policy owes
// rather than refuses (fault.ClaimWrite).
func unansweredCall(what string) error {
	return fmt.Errorf("%s claim %s: %w", what, testToken, context.DeadlineExceeded)
}

// bootSweeps is the boot's hold of a claim it found to relaunch (internal/daemon's
// launchUnfinished): at each orphan sweep it releases the claim's launch, keeps the claim for the
// next sweep where the release answers an error, relaunches it where the release answers released,
// and drops it where the release answers nothing to release. Each sweep is a probe interval apart.
func bootSweeps(t *testing.T, h *harness, sweeps int) {
	t.Helper()
	for range sweeps {
		released, err := h.m.ReleaseUnfinishedLaunch(h.ctx)
		h.settle(h.m)
		switch {
		case err != nil:
			h.advance(testProbe)
			continue
		case released:
			_ = h.handle(spawnUnfinished)
		}
		return
	}
}

// admissionAnswerLost is a store whose admission commits and then answers as a write whose answer
// the claim-write deadline cut off, as a commit whose answer a dropped connection lost, while lose
// holds.
type admissionAnswerLost struct {
	Store
	lose atomic.Bool
}

func (s *admissionAnswerLost) AdmitClaim(ctx context.Context, c Claim) (Claim, error) {
	admitted, err := s.Store.AdmitClaim(ctx, c)
	if err != nil || !s.lose.Load() {
		return admitted, err
	}
	return Claim{}, unansweredCall("admit")
}

// The boot holds a claim whose release the store refused and launches it once a release stands,
// but a decision that leaves it another way leaves its next launch to the machine: the boot's next
// sweep drops the claim with no release. Here the boot's release is refused, the operator's stop
// leaves the claim queued, the boot's sweep drops it, and the operator's resume writes the claim
// launching and starts a process, whose record the store then refuses. The rebuild over that
// launching row with no process stops the process memory alone records and makes the launch again
// at the probe interval, so the claim starts once more.
//
// The negative control is the rebuild taking every claim whose release the store once refused for
// the boot's (rebuild reading the mark of that refusal), under which it arms nothing and the claim
// stays launching with no process and nothing to launch it.
func TestABootReleaseRefusedThenLeftLeavesTheNextLaunchToTheMachine(t *testing.T) {
	t.Parallel()
	unfinished := queuedClaim()
	unfinished.State, unfinished.Generation = StateLaunching, 1
	unfinished.LaunchFrom = AutomaticLaunch()
	h, s := refusingHarness(t, unfinished)
	s.refuseWhere(func(method string, c Claim) bool { return method == "PutClaim" && c.State == StateQueued })
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); released || !errors.Is(err, s.err) {
		t.Fatalf("the boot's release = %t, %v; want the store's refusal", released, err)
	}
	h.settle(h.m)
	s.refuseWhere(nil)
	h.advance(testProbe)
	h.must(operatorStop)
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); released || err != nil {
		t.Fatalf("the boot's sweep after the stop released = %t, %v; want nothing released and no error, which drops the claim", released, err)
	}

	refused := false
	s.refuseWhere(func(method string, c Claim) bool {
		if refused || method != "PutClaim" || c.State != StateLaunching || c.Locator == nil {
			return false
		}
		refused = true
		return true
	})
	if err := h.handle(RequestSpawn{Claim: testToken, From: AskedLaunch(), Exempt: true}); !errors.Is(err, s.err) {
		t.Fatalf("the operator's resume whose record of its process the store refused answered %v, want the store's refusal", err)
	}
	h.settle(h.m)
	s.refuseWhere(nil)
	if row := h.store.load(testToken); !row.UnfinishedLaunch() {
		t.Fatalf("the row after the refused write is %s with process %+v, want the launch the resume wrote, with no process", row.State, row.Locator)
	}
	started := h.starts(testToken)
	h.advance(2 * testProbe)
	if n := h.starts(testToken) - started; n != 1 {
		t.Fatalf("two probe intervals after the refused write the claim started %d processes, want its launch made once", n)
	}
	if got := h.claim(); got.State != StateLaunching || got.Locator == nil {
		t.Fatalf("after the launch the claim is %s with process %+v, want it launching with the process it started", got.State, got.Locator)
	}
}

// The boot's release of an unfinished launch is refused, so the boot holds the claim for its next
// sweep. The operator's stop is refused too, and the read of the row after it fails, so the claim
// decides nothing until a read lands. Once the store answers again, the claim's row still names the
// launch the boot released, and it is launched once: by the boot's sweep, or by the machine, never
// by both and never by neither.
func TestABootReleaseRefusedWhoseStopTheStoreRefusedAndCouldNotReadLaunchesOnce(t *testing.T) {
	t.Parallel()
	unfinished := queuedClaim()
	unfinished.State, unfinished.Generation = StateLaunching, 1
	unfinished.LaunchFrom = AutomaticLaunch()
	h, s := refusingHarness(t, unfinished)
	s.refuseWhere(func(method string, c Claim) bool { return method == "PutClaim" && c.State == StateQueued })
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); released || !errors.Is(err, s.err) {
		t.Fatalf("the boot's release = %t, %v; want the store's refusal", released, err)
	}
	h.settle(h.m)
	s.refuseWhere(nil)
	h.advance(testProbe)

	h.store.fail("ReadClaim", brokenConnection())
	s.refuseCalls("PutClaim")
	if err := h.handle(operatorStop); !errors.Is(err, s.err) {
		t.Fatalf("the operator's stop answered %v, want the store's refusal", err)
	}
	h.settle(h.m)
	s.refuseWhere(nil)
	if lines := h.logs.lines(rereadFailedLine); len(lines) == 0 {
		t.Fatal("the row was read back after the refused stop, want the read to fail")
	}
	h.store.fail("ReadClaim", nil)

	bootSweeps(t, h, 4)
	h.advance(3 * testProbe)
	if n := h.starts(testToken); n != 1 {
		t.Fatalf("once the store answered, the claim whose release and stop the store refused started %d processes, want one", n)
	}
}

// The boot releases a claim's unfinished launch, and its relaunch meets a store that does not
// answer its admission, so the machine waits to relaunch the claim at the probe interval. The
// daemon restarts while it waits, and the claim is not an owner the workflow's next start would
// start. The row says the boot's relaunch is still owed, so the restarted daemon's boot relaunches
// the claim, once.
func TestABootRelaunchWhoseAdmissionTheStoreDidNotAnswerLaunchesOnceAfterARestart(t *testing.T) {
	t.Parallel()
	unfinished := queuedClaim()
	unfinished.State, unfinished.Generation = StateLaunching, 1
	unfinished.LaunchFrom = AutomaticLaunch()
	h, _ := refusingHarness(t, unfinished)
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
		t.Fatalf("the boot's release = %t, %v; want it released", released, err)
	}
	h.store.fail("AdmitClaim", unansweredCall("admit"))
	if err := h.handle(spawnUnfinished); err == nil {
		t.Fatal("the relaunch whose admission the store did not answer answered nil, want the admission's failure")
	}
	h.store.fail("AdmitClaim", nil)
	h.wantStarts(testToken, 0)

	h.restart()
	bootSweeps(t, h, 1)
	h.advance(2 * testProbe)
	if n := h.starts(testToken); n != 1 {
		t.Fatalf("after the restart the claim whose boot relaunch waited started %d processes, want one", n)
	}
}

// The boot's relaunch of a launch it released is admitted, and then fails before its launch is
// written: the admission's answer is lost, or the tree lifecycle check after it gets no answer. The
// admission writes the claim queued, as the release did. The daemon restarts while the machine
// waits to make the relaunch again. The row still says the boot's relaunch is owed, so the
// restarted daemon's boot relaunches the claim, once.
func TestABootRelaunchAdmittedButNotLaunchedLaunchesOnceAfterARestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fail func(h *harness, lost *admissionAnswerLost) (answer func())
	}{
		{"the admission's answer is lost", func(_ *harness, lost *admissionAnswerLost) func() {
			lost.lose.Store(true)
			return func() { lost.lose.Store(false) }
		}},
		{"the tree lifecycle check after the admission gets no answer", func(h *harness, _ *admissionAnswerLost) func() {
			h.store.fail("CheckLaunch", unansweredCall("launch"))
			return func() { h.store.fail("CheckLaunch", nil) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			unfinished := queuedClaim()
			unfinished.State, unfinished.Generation = StateLaunching, 1
			unfinished.LaunchFrom = AutomaticLaunch()
			lost := &admissionAnswerLost{}
			h, _ := refusingHarness(t, unfinished, func(h *harness) {
				lost.Store = h.deps.Store
				h.deps.Store = lost
			})
			if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
				t.Fatalf("the boot's release = %t, %v; want it released", released, err)
			}
			answer := tc.fail(h, lost)
			if err := h.handle(spawnUnfinished); err == nil {
				t.Fatal("the relaunch that failed after its admission answered nil, want the failure")
			}
			answer()
			if row := h.store.load(testToken); row.State != StateQueued || row.Locator != nil {
				t.Fatalf("the row after the admission is %s with process %+v, want it queued with none", row.State, row.Locator)
			}
			h.wantStarts(testToken, 0)

			h.restart()
			bootSweeps(t, h, 1)
			h.advance(2 * testProbe)
			if n := h.starts(testToken); n != 1 {
				t.Fatalf("after the restart the claim whose boot relaunch was admitted and not launched started %d processes, want one", n)
			}
		})
	}
}

// A claim's process dies in this daemon's run, long after the boot, and its relaunch writes the
// claim launching and starts a process whose record the store then refuses. The rebuild over that
// launching row with no process stops the process memory alone records and launches the claim
// again at the probe interval, once: no boot holds this claim, so nothing else would.
func TestADeathsRelaunchWhoseProcessRecordTheStoreRefusedLaunchesOnce(t *testing.T) {
	t.Parallel()
	h, s := refusingHarness(t, queuedClaim())
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	dead := h.locator()
	refused := false
	s.refuseWhere(func(method string, c Claim) bool {
		if refused || (method != "PutClaim" && method != "PutClaimAndDelivery") || c.Locator == nil ||
			c.Locator.Incarnation == dead.Incarnation {
			return false
		}
		refused = true
		return true
	})
	started := h.starts(testToken)
	err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}})
	if !errors.Is(err, s.err) {
		t.Fatalf("the death whose relaunch's record the store refused answered %v, want the store's refusal", err)
	}
	s.refuseWhere(nil)
	if row := h.store.load(testToken); !row.UnfinishedLaunch() {
		t.Fatalf("the row after the refused record is %s with process %+v, want the launch the relaunch wrote, with no process", row.State, row.Locator)
	}
	if n := h.starts(testToken) - started; n != 1 {
		t.Fatalf("the death's relaunch started %d processes, want the one whose record the store refused", n)
	}
	h.advance(2 * testProbe)
	if n := h.starts(testToken) - started; n != 2 {
		t.Fatalf("after the refused record the claim started %d processes in all, want one more", n-1)
	}
}

// The boot restores a claim whose launch the previous daemon left unfinished, and the operator's
// stop of it is written while the store does not answer, so memory holds the claim queued and the
// write is owed. The boot's sweep then finds no launch to release and drops the claim. The store
// refuses the owed write when the next decision repairs it, so the row still names the launch the
// previous daemon left. The rebuild over that row launches the claim, once.
func TestARestoredLaunchWhoseOwedStopTheStoreRefusedLaunchesOnce(t *testing.T) {
	t.Parallel()
	unfinished := queuedClaim()
	unfinished.State, unfinished.Generation = StateLaunching, 1
	unfinished.LaunchFrom = AutomaticLaunch()
	h, s := refusingHarness(t, unfinished)
	h.store.fail("PutClaim", brokenConnection())
	if err := h.handle(operatorStop); err == nil {
		t.Fatal("the stop whose write the store did not answer answered nil, want its owed write's failure")
	}
	h.store.fail("PutClaim", nil)
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); released || err != nil {
		t.Fatalf("the boot's sweep after the owed stop released = %t, %v; want nothing released and no error, which drops the claim", released, err)
	}
	s.refuseCalls("PutClaim")
	if err := h.handle(RequestDeliver{Claim: testToken, Task: "review the plan"}); !errors.Is(err, s.err) {
		t.Fatalf("the decision that repairs the owed stop answered %v, want the store's refusal", err)
	}
	s.refuseWhere(nil)
	if row := h.store.load(testToken); !row.UnfinishedLaunch() {
		t.Fatalf("the row after the refused repair is %s with process %+v, want the launch the previous daemon left", row.State, row.Locator)
	}
	h.advance(2 * testProbe)
	if n := h.starts(testToken); n != 1 {
		t.Fatalf("after the refused repair the claim started %d processes, want one", n)
	}
}
