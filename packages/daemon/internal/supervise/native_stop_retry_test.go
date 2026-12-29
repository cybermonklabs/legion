package supervise

import (
	"errors"
	"testing"
)

// TestARetryAskedAfterANativeStopLiftsItAndAQueuedRetryDoesNot holds spec R36 ("No older queued start, wait or
// retry starts stopped work") against the ruling that a retry asked after the stop lifts it: a retry of an outbox
// start row written before the stop is refused while the stop mark holds, and a retry with no row starts the
// claim and clears the mark.
func TestARetryAskedAfterANativeStopLiftsItAndAQueuedRetryDoesNot(t *testing.T) {
	t.Parallel()
	for _, by := range []Asker{AskedByOperator, AskedByController} {
		t.Run(string(by), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			h.must(RequestStop{Claim: h.token, By: by})
			h.wantState(StateQueued)
			if c := h.claim(); !c.StopHolds() {
				t.Fatalf("after the %s's stop the claim holds stop mark %d at last start row %d, want the mark holding",
					by, c.StoppedStartRow, c.LastStartRow)
			}

			err := h.handle(RequestRetry{Claim: h.token, Row: max(h.claim().LastStartRow, 1)})
			if !errors.Is(err, ErrStopHolds) {
				t.Fatalf("the retry of a start row written before the %s's stop = %v, want ErrStopHolds (R36)", by, err)
			}
			h.wantState(StateQueued)
			if c := h.claim(); !c.StopHolds() {
				t.Fatalf("after the refused queued retry the claim holds stop mark %d at last start row %d, want the mark holding",
					c.StoppedStartRow, c.LastStartRow)
			}

			h.must(RequestRetry{Claim: h.token})
			h.wantState(StateLaunching)
			if c := h.claim(); c.StopHolds() || c.StoppedStartRow != 0 {
				t.Fatalf("after a retry asked after the %s's stop the claim holds stop mark %d at last start row %d, want the mark lifted",
					by, c.StoppedStartRow, c.LastStartRow)
			}
		})
	}
}
