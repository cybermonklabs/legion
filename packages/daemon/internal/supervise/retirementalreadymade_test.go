package supervise

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestARetirementAlreadyMadeIsReadAsTheStoresOwnRatherThanAFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	delivery := h.pending().ID

	h.store.mu.Lock()
	row := h.store.claims[testToken]
	row.State = StateIdle
	h.store.claims[testToken] = row
	delete(h.store.deliveries, testToken)
	h.store.mu.Unlock()

	h.m.mu.Lock()
	h.m.claim.State = StateIdle
	err := h.m.retirePending(h.ctx)
	h.m.mu.Unlock()
	if err != nil {
		t.Fatalf("read the committed retirement: %v", err)
	}

	h.wantState(StateIdle)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want %s gone: the store holds no such delivery, so memory holds none either", p, delivery)
	}
	if h.m.owedWrite == nil {
		t.Fatal("the later claim write was not left owed")
	}
	if lines := h.logs.lines("the store holds no such delivery", delivery); len(lines) != 1 {
		t.Fatalf("the refusal is logged %d times, want once: %v", len(lines), lines)
	}
	h.observe(runtime.Alive)
	stored := h.store.load(testToken)
	if stored.State != StateIdle {
		t.Fatalf("the committed row reads %s, want idle", stored.State)
	}
	if stored.Pending != nil {
		t.Fatalf("the stored claim holds %+v, want no delivery", stored.Pending)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
}

func TestARetirementAlreadyMadeKeepsItsCompletedPhase(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	want := PhaseCompletion{Session: "ses-worker", Generation: 1, Phase: "testing", Entry: 4}
	h.store.mu.Lock()
	row := h.store.claims[testToken]
	row.State = StateIdle
	row.CompletedPhase = want
	h.store.claims[testToken] = row
	delete(h.store.deliveries, testToken)
	h.store.mu.Unlock()

	var wakes []string
	h.m.mu.Lock()
	h.m.deps.DeliveryHoldEnds = func(_ Claim, source string) {
		wakes = append(wakes, source)
		if got := h.store.load(testToken); got.Pending != nil || got.CompletedPhase != want {
			t.Errorf("hold ended before retirement committed: pending=%+v, completion=%+v", got.Pending, got.CompletedPhase)
		}
	}
	err := h.m.retirePending(h.ctx)
	h.m.mu.Unlock()
	if err != nil {
		t.Fatalf("read the committed retirement: %v", err)
	}
	if !slices.Equal(wakes, []string{PendingTaskHold}) {
		t.Errorf("after reading the committed retirement, hold wakes = %q, want one from the pending task", wakes)
	}
	h.observe(runtime.Alive)
	if !slices.Equal(wakes, []string{PendingTaskHold}) {
		t.Errorf("after repairing the later claim write, hold wakes = %q, want the original wake alone", wakes)
	}
	if got := h.store.load(testToken).CompletedPhase; got != want {
		t.Fatalf("the stored completion after a committed retirement is %+v, want %+v", got, want)
	}
}

func TestAnOwedRetirementAlreadyMadeKeepsItsCompletedPhase(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(StreamTurnEnd{Claim: testToken}); !errors.Is(err, errBoom) {
		t.Fatalf("the first retirement returned %v, want the lost answer", err)
	}
	h.store.fail("RetireDelivery", nil)
	want := PhaseCompletion{Session: "ses-worker", Generation: 1, Phase: "testing", Entry: 4}
	h.store.mu.Lock()
	row := h.store.claims[testToken]
	row.State, row.CompletedPhase = StateIdle, want
	h.store.claims[testToken] = row
	delete(h.store.deliveries, testToken)
	h.store.mu.Unlock()
	h.observe(runtime.Alive)
	if got := h.store.load(testToken).CompletedPhase; got != want {
		t.Fatalf("the stored completion after repairing the retirement is %+v, want %+v", got, want)
	}
}

func TestACommittedRetirementKeepsOwedActionsAndTheNextEvent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	h.reach(StateWorking)
	pending := h.pending()
	loc := h.locator()
	h.store.mu.Lock()
	delete(h.store.deliveries, h.token)
	h.store.mu.Unlock()
	h.m.mu.Lock()
	h.m.claim.Pending = nil
	h.m.owedWrite = &owedClaimWrite{
		retire: pending.ID,
		after: afterRecord{
			stops:  []processStop{{loc: &loc}},
			revoke: []Enrollment{{ID: "owed-enrollment"}},
		},
	}
	h.m.mu.Unlock()
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantCalls("Suspend", 1)
	if got := broker.revocations(); !slices.Equal(got, []string{"owed-enrollment"}) {
		t.Fatalf("revocations = %v, want the owed enrollment revoked", got)
	}
	h.wantState(StateIdle)
}

func TestAnOwedPauseDoesNotEraseACommittedRetirement(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "test the change", Phase: "testing", Generation: 1,
		Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4})
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(StreamTurnEnd{Claim: h.token}); !errors.Is(err, errBoom) {
		t.Fatalf("the first retirement returned %v, want a lost answer", err)
	}
	h.store.fail("RetireDelivery", nil)
	stops := &stopTransaction{store: h.store}
	h.m.mu.Lock()
	if h.m.owedWrite == nil || h.m.owedWrite.retire == "" {
		h.m.mu.Unlock()
		t.Fatal("the failed retirement left no retirement owed")
	}
	want := h.m.owedWrite.completion
	if want.Session == "" {
		h.m.mu.Unlock()
		t.Fatal("the failed retirement has no completion to commit")
	}
	h.m.deps.PauseStopped = stops.PauseStopped
	h.m.owedWrite.stops = []PauseStop{{Pause: 7}}
	h.m.mu.Unlock()
	h.store.mu.Lock()
	row := h.store.claims[testToken]
	row.State, row.CompletedPhase = StateIdle, want
	h.store.claims[testToken] = row
	delete(h.store.deliveries, testToken)
	h.store.mu.Unlock()
	h.observe(runtime.Alive)
	if got := h.store.load(testToken).CompletedPhase; got != want {
		t.Fatalf("the pause repair overwrote the committed completion %+v with %+v", want, got)
	}
	stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7}, landed: true})
}

func TestAnOwedPauseDoesNotEraseOtherStoredCompletion(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(StreamTurnEnd{Claim: testToken}); !errors.Is(err, errBoom) {
		t.Fatalf("the first retirement returned %v, want a lost answer", err)
	}
	h.store.fail("RetireDelivery", nil)
	stops := &stopTransaction{store: h.store}
	h.m.mu.Lock()
	if h.m.owedWrite == nil || h.m.owedWrite.retire == "" {
		h.m.mu.Unlock()
		t.Fatal("the failed retirement left no retirement owed")
	}
	h.m.deps.PauseStopped = stops.PauseStopped
	h.m.owedWrite.stops = []PauseStop{{Pause: 7}}
	h.m.mu.Unlock()
	want := PhaseCompletion{Session: "ses-worker", Generation: 1, Phase: "testing", Entry: 4}
	h.store.mu.Lock()
	row := h.store.claims[testToken]
	row.State, row.CompletedPhase = StateIdle, want
	h.store.claims[testToken] = row
	delete(h.store.deliveries, testToken)
	h.store.mu.Unlock()
	h.observe(runtime.Alive)
	if got := h.store.load(testToken).CompletedPhase; got != want {
		t.Fatalf("the pause repair overwrote the stored completion %+v with %+v", want, got)
	}
	stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7}, landed: true})
}

// that met the refusal, because a turn's end settles twice: once in its own row (turnEnded), which
// is where the refusal is met, and once at the end of Handle, which is where the mark is read. The
func TestARetirementUnderAnotherIdLeavesTheClaimDeciding(t *testing.T) {
	t.Parallel()
	h, counted := newCountedHarness(t)
	h.reach(StateWorking)
	delivery := h.pending().ID

	other := Delivery{ID: "delivery-other", Task: "another task", QueuedAt: h.clock.Now()}
	h.store.mu.Lock()
	h.store.deliveries[testToken] = other
	h.store.mu.Unlock()

	attempted := counted.mark()
	err := h.handle(StreamTurnEnd{Claim: testToken})

	if !errors.Is(err, ErrOtherDelivery) {
		t.Fatalf("the turn end returned %v, want the store's refusal of a row holding another delivery", err)
	}
	if errors.Is(err, ErrNoSuchDelivery) {
		t.Fatal("the refusal reads as a retirement already made; the two are opposite answers and the sentinels must not wrap")
	}
	for _, id := range []string{delivery, other.ID} {
		if !strings.Contains(err.Error(), id) {
			t.Errorf("the refusal does not name %s: %v", id, err)
		}
	}
	asked := counted.writes()[attempted:]
	refused := slices.Index(asked, "RetireDelivery")
	if refused < 0 {
		t.Fatalf("the decision asked for %v, want the retirement of the delivery the turn ran", asked)
	}
	if want := []string{"RetireDelivery", "PutClaimAndDelivery", "RetireDelivery"}; !slices.Equal(asked[refused:], want) {
		t.Errorf("the refusal was followed by %v, want %v: the row lacks exactly the delivery memory holds", asked[refused:], want)
	}

	if p := h.claim().Pending; p != nil {
		t.Errorf("pending = %+v, want none: %s was written to the row and retired there", p, delivery)
	}
	if stored, ok := h.store.delivery(testToken); ok {
		t.Errorf("the store holds %+v, want none: %s was written over %s and retired with it", stored, delivery, other.ID)
	}
	if h.m.unsaved {
		t.Error("the delivery reads unsaved after the write that put it on the row and the retirement that followed")
	}
	if h.m.owedWrite != nil {
		t.Fatal("the refused retirement left a claim write owed; only the retirement the store had already made owes one")
	}
	if lines := h.logs.lines("the store holds no such delivery"); len(lines) != 0 {
		t.Fatalf("the refusal was logged as a retirement already made: %v", lines)
	}
	if owed := h.records.of(owedWriteLine); len(owed) != 0 {
		t.Fatalf("the owed write was logged %d times, want never: %v", len(owed), owed)
	}

	later := []Event{
		StreamTurnStart{Claim: testToken},
		StreamTurnEnd{Claim: testToken},
		StreamTurnStart{Claim: testToken},
	}
	want := []ClaimState{StateWorking, StateIdle, StateWorking}
	applied := 0
	for i, ev := range later {
		if err := h.handle(ev); err != nil {
			t.Errorf("the claim refused %T after the one decision the refusal cost: %v", ev, err)
			continue
		}
		if got := h.state(); got != want[i] {
			t.Errorf("%T left the claim %s, want %s: the event never reached the transition table", ev, got, want[i])
			continue
		}
		applied++
	}
	if applied != len(later) {
		t.Fatalf("%d of the claim's %d later events were applied, want every one of them: the claim decides from the next event on",
			applied, len(later))
	}
}
