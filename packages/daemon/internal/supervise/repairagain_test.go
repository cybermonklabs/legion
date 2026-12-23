package supervise

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A repair that fails again costs the decision nothing. It keeps the mark, says so once, and the
// decision goes on to its own row with the event behind it applied: the repair returns nothing,
// precisely so that its failure cannot reach supervisor.decisionFailed in internal/daemon, which
// logs an error and drops the event. An event dropped for a write the database did not take is
// the fault this change exists to end, so a database still away must cost no more than the write
// it is still refusing.
func TestWhenTheRepairFailsAgainTheDecisionStillGoesOn(t *testing.T) {
	t.Parallel()
	h, counted := owedTurnStart(t)
	h.m.deps.DeliveryWaits = func(Claim, bool, string) error { return errBoom }
	written := len(h.records.of(owedWriteLine))
	attempted := counted.mark()

	// The store is still refusing claim writes. The task's own write is of the delivery, which
	// the outage is not on. A pod hold keeps publication from adding another decision.
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})

	if h.m.owedWrite == nil {
		t.Fatal("the repair that failed again dropped the mark; the write would be lost with it")
	}
	lines := h.records.of(owedWriteLine)[written:]
	if len(lines) != 1 {
		t.Fatalf("the failed repair wrote %d lines, want the one an operator counts: %v", len(lines), lines)
	}
	if lines[0].level != slog.LevelWarn {
		t.Fatalf("the owed line is %s, want WARN", lines[0].level)
	}
	for _, key := range []string{"store", "error"} {
		if _, ok := lines[0].attr(key); !ok {
			t.Fatalf("the owed line carries no %s; a reader follows the write by it", key)
		}
	}
	if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"PutClaim", "PutDelivery"}) {
		t.Fatalf("the decision asked for %v, want the repair's refused claim write and the task's own delivery write", asked)
	}
	if p := h.claim().Pending; p == nil || p.Task != "the task" {
		t.Fatalf("pending = %+v, want the task the deliver carried: the event was applied, not dropped", p)
	}
	if _, ok := h.store.delivery(testToken); !ok {
		t.Fatal("the task's delivery was not written; the decision stopped at the failed repair")
	}
}

// A card taken by a ready agent writes its claim working and its delivery confirmed in one
// transaction. The repair must write both together and report the working transition only
// once they land, since an unconfirmed delivery beside a working claim does not record the take.
func TestAConfirmOwedWriteIsMadeWholeWithItsReport(t *testing.T) {
	t.Parallel()
	h, counted := newCountedHarness(t)
	reports := watchReports(h)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	delivery := h.pending().ID
	h.store.fail("PutClaim", brokenConnection())

	if err := h.handle(StreamCardTaken{Claim: testToken, EventID: h.pending().EventID}); err == nil {
		t.Fatal("the confirmation whose write failed returned no error")
	}

	h.wantState(StateWorking)
	if h.m.owedWrite == nil {
		t.Fatal("the confirmation's failed write left no mark")
	}
	if owed := h.records.of(owedWriteLine); len(owed) != 1 {
		t.Fatalf("the owed write is logged %d times, want once", len(owed))
	} else if store, ok := owed[0].attr("store"); !ok || store.String() != "PutClaimAndDelivery" {
		t.Fatalf("the owed line names the store method %v, want the transaction that writes both rows", store)
	}
	if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady}) {
		t.Fatalf("the daemon was told %v; the confirmation's working is owed until its write lands", seen)
	}

	h.store.fail("PutClaim", nil)
	attempted := counted.mark()
	h.observe(runtime.Alive)

	if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"PutClaimAndDelivery"}) {
		t.Fatalf("the repairing decision asked for %v, want the one transaction that writes both rows once", asked)
	}
	stored := h.store.load(testToken)
	if stored.State != StateWorking {
		t.Fatalf("the repaired row reads %s, want working", stored.State)
	}
	if stored.Pending == nil || stored.Pending.ID != delivery || stored.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the stored delivery is %+v, want %s written confirmed beside the working claim", stored.Pending, delivery)
	}
	if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking}) {
		t.Fatalf("the daemon was told %v, want the confirmation's owed working made when its write landed", seen)
	}
}
