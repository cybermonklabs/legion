//go:build testhooks

package githubrate

import (
	"net/http"
	"testing"
	"time"
)

// A repair request is counted once, never zero times, while the Counter records its answer: the
// Counter records the answer and settles the request's charge in one step under its lock.
// Installation 101's REST core counter is at 8,999 of 15,000, one under the 9,000 ceiling, and the
// repair's request is admitted. GitHub answers it at 9,000. An admission that runs under the
// Counter's lock right after the charge settles is refused at the ceiling; right after the round
// trip, before the attempt's end, the count is 9,000 with no charge; and the next admission is
// refused. The controls: a Counter that settled the charge in its own lock section before it
// recorded the answer admits the request in that gap, at 8,999 with no charge; one that settled it
// at the attempt's end shows 9,000 and a charge after the round trip.
func TestARepairRequestIsCountedOnceWhileItsAnswerIsRecorded(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	reset := now.Add(30 * time.Minute)
	counter := repairCounter(t, &now, 8999, reset)
	ticket, res := counter.Admit("101", Core, repairCeiling, repairFresh, false)
	if res.Verdict != Admitted {
		t.Fatalf("the request at 8,999 of 15,000 was answered %v, want it admitted", res.Verdict)
	}
	var between AdmitResult
	counter.settled = func() { _, between = counter.admitLocked("101", Core, repairCeiling, repairFresh, false) }
	if err := repairAttempt(t, t.Context(), counter, "ghs_r", ticket, func() (*http.Response, error) {
		return coreAnswer(http.StatusOK, 9000, reset), nil
	}); err != nil {
		t.Fatal(err)
	}
	counter.settled = nil
	if between.Verdict != AtCeiling {
		t.Errorf("an admission right after the charge settled was answered %v with %d used and %d charges, want the ceiling",
			between.Verdict, between.Window.Used, between.Charges)
	}
	if w, charges, ok := counter.RepairCount("101", Core); !ok || w.Used != 9000 || charges != 0 {
		t.Errorf("right after the round trip the count is %d used and %d charges (%t), want 9,000 and none", w.Used, charges, ok)
	}
	if _, res := counter.Admit("101", Core, repairCeiling, repairFresh, false); res.Verdict != AtCeiling {
		t.Errorf("the next admission was answered %v, want the ceiling", res.Verdict)
	}
}
