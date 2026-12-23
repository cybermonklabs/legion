package supervise

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type reported struct {
	claim Claim
	state ClaimState
}

func watchReports(h *harness) func() []reported {
	var mu sync.Mutex
	var seen []reported
	h.m.OnDurableState(func(c Claim, state ClaimState) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, reported{claim: c, state: state})
	})
	return func() []reported {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func states(reports []reported) []ClaimState {
	seen := make([]ClaimState, 0, len(reports))
	for _, r := range reports {
		seen = append(seen, r.state)
	}
	return seen
}

func TestTheOwedReportsAreMadeWhenTheWriteLandsAndNotBefore(t *testing.T) {
	t.Parallel()
	t.Run("two decisions' reports are made in the order they were owed", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateRegistered)
		reports := watchReports(h)
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err == nil {
			t.Fatal("the ready whose write failed returned no error")
		}
		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		h.wantState(StateWorking)
		if seen := reports(); len(seen) != 0 {
			t.Fatalf("the daemon was told %v while the writes were still owed", states(seen))
		}

		h.store.fail("PutClaim", nil)
		h.observe(runtime.Alive)

		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking}) {
			t.Fatalf("the repair reported %v, want ready then working, in the order the decisions owed them", seen)
		}
		if stored := h.store.load(testToken); stored.State != StateWorking {
			t.Fatalf("the repaired row reads %s, want working: the reports follow the write, never lead it", stored.State)
		}
	})

	// A claim-only write can make the owed report even while the delivery's table is down.
	// Recording another entry writes the claim alone. The take is still owed on the delivery
	// row, but writing that row once the outage lifts must not report the working state twice.
	t.Run("a claim write that lands makes the owed report", func(t *testing.T) {
		h := newHarness(t)
		reports := watchReports(h)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		h.store.fail("PutDelivery", brokenConnection())

		if err := h.handle(StreamCardTaken{Claim: testToken, EventID: h.pending().EventID}); err == nil {
			t.Fatal("the confirmation whose write failed returned no error")
		}
		if h.m.owedWrite == nil {
			t.Fatal("the failed confirmation left no mark")
		}
		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady}) {
			t.Fatalf("the failed take reported %v, want only the ready", seen)
		}
		if err := h.m.EntryGiven(h.ctx, "", 1); err != nil {
			t.Fatalf("record a new entry on the claim: %v", err)
		}
		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking}) {
			t.Fatalf("the claim write reported %v, want the ready and the confirmation's owed working", seen)
		}
		if stored := h.store.load(testToken); stored.GivenEntry != 1 || stored.Pending == nil || !stored.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("stored entry %d, pending %+v, want entry 1 and the delivery still unconfirmed", stored.GivenEntry, stored.Pending)
		}
		if h.m.owedWrite != nil {
			t.Fatal("the claim write that landed left the write owed; a landing claim write is the repair")
		}

		h.store.fail("PutDelivery", nil)
		h.observe(runtime.Alive)
		if p := h.store.load(testToken).Pending; p == nil || p.ConfirmedAt.IsZero() {
			t.Fatalf("stored pending = %+v, want the take written after the outage ended", p)
		}
		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking}) {
			t.Fatalf("repairing the delivery reported %v, want no second working report", seen)
		}
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
		h.must(StreamTurnStart{Claim: testToken})
		h.wantState(StateWorking)

		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking, StateWorking}) {
			t.Fatalf("the daemon was told %v, want ready, the confirmation's owed working, and the foreign turn's own working", seen)
		}
	})

	t.Run("a repair that fails at the head of a decision whose own write lands reports the owed first", func(t *testing.T) {
		h, counted := newCountedHarness(t)
		reports := watchReports(h)
		h.reach(StateRegistered)
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err == nil {
			t.Fatal("the ready whose write failed returned no error")
		}
		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		h.wantState(StateWorking)
		// The pod hold isolates the queue's delivery-only write from publication: the pending
		// delivery remains beside the owed claim write, so repair will try to write both rows.
		h.m.deps.DeliveryWaits = func(Claim, bool, string) error { return errBoom }
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		if h.claim().Pending == nil {
			t.Fatal("the queued task left no pending delivery; a repair of both rows is what this test needs")
		}
		if h.m.owedWrite == nil {
			t.Fatal("the delivery's own write cleared the mark the two failed decisions left")
		}
		if seen := reports(); len(seen) != 0 {
			t.Fatalf("the daemon was told %v while the writes were still owed", states(seen))
		}

		h.store.fail("PutClaim", nil)
		h.store.fail("PutDelivery", brokenConnection())
		attempted := counted.mark()

		h.must(RequestReady{Claim: testToken, Generation: h.generation(), Session: session})

		if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"PutClaimAndDelivery", "PutClaim"}) {
			t.Fatalf("the decision asked for %v, want the repair of both rows, refused, and then its own claim write", asked)
		}
		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking, StateReady}) {
			t.Fatalf("the daemon was told %v, want the owed ready and working, in that order, and the landing decision's own ready last", seen)
		}
		if h.m.owedWrite != nil {
			t.Fatal("the claim write that landed left the write owed; a landing claim write is the repair")
		}
		if repaired := h.records.of(repairedWriteLine); len(repaired) != 1 {
			t.Fatalf("the repaired line was written %d times, want once", len(repaired))
		} else if store, ok := repaired[0].attr("store"); !ok || store.String() != "PutClaim" {
			t.Fatalf("the repaired line names the store method %v, want the claim write that landed", store)
		}
	})

	t.Run("a report of a generation the claim has left is dropped", func(t *testing.T) {
		h := newHarness(t)
		reports := watchReports(h)
		h.reach(StateReady)
		owedAt := h.generation()
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		_ = h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
		if now := h.generation(); now == owedAt {
			t.Fatalf("the claim is still at generation %d; the death was to relaunch it into the next", now)
		}
		if h.m.owedWrite == nil {
			t.Fatal("the failed launch write cleared the mark the turn start left")
		}

		h.store.fail("PutClaim", nil)
		h.advance(testProbe)

		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady}) {
			t.Fatalf("the daemon was told %v; the owed working named a generation the claim has left", seen)
		}
		if dropped := h.logs.lines("an owed report is dropped", "the claim has left the generation it was owed at"); len(dropped) != 1 {
			t.Fatalf("the dropped report is logged %d times, want once: %v", len(dropped), dropped)
		}
	})

	t.Run("a repair whose own write the server judged drops the reports it held", func(t *testing.T) {
		h, counted := newCountedHarness(t)
		reports := watchReports(h)
		h.reach(StateReady)
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		h.wantState(StateWorking)
		if err := h.handle(StreamTurnEnd{Claim: testToken}); err == nil {
			t.Fatal("the turn end whose write failed returned no error")
		}
		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the second turn start whose write failed returned no error")
		}
		h.wantState(StateWorking)
		if h.m.owedWrite == nil {
			t.Fatal("the failed turn starts left no mark; the working reports they owe are what this row drops")
		}
		if held := len(h.m.owedWrite.reports); held != 2 {
			t.Fatalf("the mark holds %d reports, want the two working transitions whose writes failed", held)
		}
		written := len(h.records.of(RefusedWriteLine))

		refusal := &pgconn.PgError{Code: "23505", Message: "duplicate key value violates unique constraint", Severity: "ERROR"}
		h.store.fail("PutClaim", refusal)
		attempted := counted.mark()

		if err := h.handle(RequestDeliver{Claim: testToken, Task: "the task"}); !errors.Is(err, refusal) {
			t.Fatalf("the deliver whose repair the server refused returned %v, want the refusal", err)
		}

		if h.m.owedWrite != nil {
			t.Fatal("the repair the server refused kept the mark; that write would be made again at every decision for the life of the daemon")
		}
		h.wantState(StateReady)
		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady}) {
			t.Fatalf("the daemon was told %v, want the ready alone: the owed working names a state the store never took", seen)
		}
		lines := h.records.of(RefusedWriteLine)[written:]
		if len(lines) != 1 {
			t.Fatalf("the drop wrote %d lines, want the one that is the whole record of it: %v", len(lines), lines)
		}
		line := lines[0]
		if got, ok := line.attr("claim"); !ok || got.String() != string(h.token) {
			t.Fatalf("the line carries claim %v (present %v), want %s", got, ok, h.token)
		}
		if got, ok := line.attr("store"); !ok || got.String() != "PutClaim" {
			t.Fatalf("the line names the store method %v, want the repair's own claim write", got)
		}
		if got, ok := line.attr("error"); !ok {
			t.Fatal("the line carries no error; it is the only record of what the server refused")
		} else if err, isErr := got.Any().(error); !isErr || !errors.Is(err, refusal) {
			t.Fatalf("the line carries error %v, want the server's own refusal %v", got, refusal)
		}
		if got, ok := line.attr("sqlstate"); !ok || got.String() != refusal.Code {
			t.Fatalf("the line reads sqlstate %v (present %v), want %s: the server's code for the refused write", got, ok, refusal.Code)
		}
		if got, ok := line.attr("droppedStops"); !ok || got.Int64() != 0 {
			t.Fatalf("the line reads droppedStops %v (present %v), want 0: the mark held no pause stop", got, ok)
		}
		if got, ok := line.attr("droppedReports"); !ok || got.Int64() != 2 {
			t.Fatalf("the line reads droppedReports %v (present %v), want 2: the reports the dropped write held", got, ok)
		}

		if asked := counted.writes()[attempted:]; !slices.Equal(asked, []string{"PutClaim"}) {
			t.Fatalf("the decision asked for %v, want the refused repair alone", asked)
		}
		if p := h.claim().Pending; p != nil {
			t.Fatalf("pending = %+v, want none: the decision ended at the refused repair", p)
		}

		h.store.fail("PutClaim", nil)
		h.advance(testProbe)
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		h.must(StreamTurnStart{Claim: testToken})
		h.wantState(StateWorking)
		if stored := h.store.load(testToken); stored.State != StateWorking {
			t.Fatalf("the turn's start stored %s, want working: this row needs a later write that lands", stored.State)
		}
		if seen := states(reports()); !slices.Equal(seen, []ClaimState{StateReady, StateWorking}) {
			t.Fatalf("the daemon was told %v after a write that landed, want the ready and this turn's working: the dropped reports are gone for good", seen)
		}
	})

	t.Run("each report carries the claim of its own decision", func(t *testing.T) {
		h := newHarness(t)
		reports := watchReports(h)
		h.reach(StateReady)
		h.store.fail("PutClaim", brokenConnection())

		if err := h.handle(StreamTurnStart{Claim: testToken}); err == nil {
			t.Fatal("the turn start whose write failed returned no error")
		}
		_ = h.handle(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)

		h.store.fail("PutClaim", nil)
		h.observe(runtime.Alive)

		seen := reports()
		if states := states(seen); !slices.Equal(states, []ClaimState{StateReady, StateWorking}) {
			t.Fatalf("the daemon was told %v, want ready then the owed working", states)
		}
		owed := seen[len(seen)-1]
		if owed.claim.State != StateWorking {
			t.Fatalf("the owed report carries a claim reading %s, want the working claim of the decision that owed it", owed.claim.State)
		}
		if owed.claim.Generation != h.generation() {
			t.Fatalf("the owed report carries generation %d, want %d: the daemon keys the fact on it",
				owed.claim.Generation, h.generation())
		}
		if stored := h.store.load(testToken); stored.State != StateIdle {
			t.Fatalf("the repaired row reads %s, want idle: the repair writes the claim as the machine holds it now", stored.State)
		}
	})
}
