package supervise

import (
	"errors"
	"testing"
)

// A runtime suspend that fails while a rule-resuming agent becomes ready leaves the daemon's
// launch-time hold intact and retries it at the probe interval. The claim must not remain ready
<<<<<<< ours
// with an in-memory-only operator hold.
func TestAReadyTimeOperatorSuspendFailureRetriesItsHold(t *testing.T) {
	t.Parallel()
||||||| base
// with an in-memory-only operator hold.
func TestAReadyTimeOperatorSuspendFailureRetriesItsHold(t *testing.T) {
=======
// with an in-memory-only hold.
func TestAReadyTimeSuspendFailureRetriesItsHold(t *testing.T) {
>>>>>>> theirs
	h := newHarness(t)
	suspendedBy(h, SuspendedByDaemon)
	h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase"})
	if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the tree lingers", By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("daemon suspend during launch = %v, want ErrSuspendHeld", err)
	}
	h.connect()
	h.register()
	h.rt.FailSuspend(errors.New("the runtime refused the stop"))
	if err := h.handle(RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err == nil {
		t.Fatal("ready with a failed suspend succeeded, want the runtime failure")
	}
	if got := h.claim(); got.State != StateReady || !got.SuspensionHeld || got.SuspensionHeldBy != SuspendedByDaemon {
		t.Fatalf("after the failed ready-time stop %+v, want ready with the daemon's hold intact", got)
	}
	h.rt.FailSuspend(nil)
	h.advance(testProbe)
	h.wantState(StateSuspended)
	if got := h.claim().SuspendedBy; got != SuspendedByDaemon {
		t.Fatalf("the retry suspended by %q, want daemon", got)
	}
}
