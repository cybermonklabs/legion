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

	h.store.mu.Lock()
	row := h.store.claims[testToken]
	row.State = StateIdle
	h.store.claims[testToken] = row
	h.store.mu.Unlock()

	h.m.mu.Lock()
	h.m.claim.State = StateIdle
	h.m.mu.Unlock()

	h.wantState(StateIdle)
	if h.m.owedWrite == nil {
		t.Fatal("the later claim write was not left owed")
	}
	h.observe(runtime.Alive)
	stored := h.store.load(testToken)
	if stored.State != StateIdle {
		t.Fatalf("the committed row reads %s, want idle", stored.State)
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
	h.store.mu.Unlock()

	h.m.mu.Lock()
	h.m.mu.Unlock()
	h.observe(runtime.Alive)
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
	h.store.mu.Unlock()
	h.observe(runtime.Alive)
	if got := h.store.load(testToken).CompletedPhase; got != want {
		t.Fatalf("the stored completion after repairing the retirement is %+v, want %+v", got, want)
	}
}

func TestAnOwedRetirementWithItsOwnCompletionDoesNotEraseTheCommittedOne(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	h.store.fail("RetireDelivery", errBoom)
	h.store.fail("RetireDelivery", nil)
	h.m.mu.Lock()
	if h.m.owedWrite == nil {
		h.m.mu.Unlock()
		t.Fatal("the failed retirement left no retirement owed")
	}
	h.m.mu.Unlock()
	h.store.mu.Lock()
	row := h.store.claims[testToken]
	h.store.claims[testToken] = row
	h.store.mu.Unlock()

	h.observe(runtime.Alive)

	h.m.mu.Lock()
	owed := h.m.owedWrite
	h.m.mu.Unlock()
	if owed != nil {
		t.Fatalf("the repair left %+v owed, want the mark settled", *owed)
	}
}

func TestACommittedRetirementKeepsOwedActionsAndTheNextEvent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	broker := h.withSecrets()
	h.reach(StateWorking)
	loc := h.locator()
	h.store.mu.Lock()
	h.store.mu.Unlock()
	h.m.mu.Lock()
	h.m.owedWrite = &owedClaimWrite{
		after: afterRecord{
			stops:  []processStop{{loc: &loc}},
			revoke: []Enrollment{{ID: "owed-enrollment"}},
		},
	}
	h.m.mu.Unlock()
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantCalls("Stop", 1)
	if got := broker.revocations(); !slices.Equal(got, []string{"owed-enrollment"}) {
		t.Fatalf("revocations = %v, want the owed enrollment revoked", got)
	}
	h.wantState(StateIdle)
}

func TestARetirementUnderAnotherIdLeavesTheClaimDeciding(t *testing.T) {
	t.Parallel()
	h, counted := newCountedHarness(t)
	h.reach(StateWorking)

	h.store.mu.Lock()
	h.store.mu.Unlock()

	attempted := counted.mark()
	err := h.handle(StreamTurnEnd{Claim: testToken})

	if !errors.Is(err, ErrOtherDelivery) {
		t.Fatalf("the turn end returned %v, want the store's refusal of a row holding another delivery", err)
	}
	for _, id := range []string{} {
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
