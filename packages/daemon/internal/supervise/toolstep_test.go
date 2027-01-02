package supervise

import (
	"errors"
	"testing"
	"time"
)

func TestATurnRecordsItsStartAsTheLastStep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.advance(time.Second)
	started := h.clock.Now()
	h.must(StreamTurnStart{Claim: h.token})

	step := h.store.step(h.token)
	if !step.TurnStartedAt.Equal(started) {
		t.Fatalf("the turn's start = %s, want %s", step.TurnStartedAt, started)
	}
	if last := step.LastStep(); !last.Equal(started) {
		t.Fatalf("the claim's last step = %s, want the turn's start %s", last, started)
	}
}

// The start of a turn moves the claim's issue. A turn that is no work of the agent, such as a command that Claude Code answers
// itself, moves nothing: a person who looks at an agent does not make its issue look busy.
func TestATurnWithoutWorkLeavesTheStartOfTheLastTurnWithWork(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	worked := h.store.step(h.token)
	if worked.TurnStartedAt.IsZero() {
		t.Fatal("UNKNOWN: the record has no start of the turn with work, so this test sees no change of it")
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.advance(time.Hour)
	h.must(StreamTurnStart{Claim: h.token, NoWork: true})
	h.wantState(StateWorking)
	if step := h.store.step(h.token); step != worked {
		t.Errorf("the record in a turn without work = %+v, want it as the turn with work left it: %+v", step, worked)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.advance(time.Hour)
	h.must(StreamTurnStart{Claim: h.token})
	if step := h.store.step(h.token); !step.TurnStartedAt.Equal(h.clock.Now()) {
		t.Errorf("the next turn with work started at %s in the record, want %s", step.TurnStartedAt, h.clock.Now())
	}
}

func TestATurnWithoutWorkIsSavedAsWorking(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	before := h.store.step(h.token)
	h.must(StreamTurnStart{Claim: h.token, NoWork: true})
	saved := h.store.load(h.token)
	if saved.State != StateWorking || saved.LastTurnStart.IsZero() {
		t.Errorf("the saved claim is %s with the turn's start %s, want it working with that start", saved.State, saved.LastTurnStart)
	}
	if step := h.store.step(h.token); step != before {
		t.Errorf("the record of the work is %+v, want it left as it was: %+v", step, before)
	}
}

func TestATurnWithoutWorkPassesOnTheErrorOfItsWrite(t *testing.T) {
	t.Parallel()
	for _, noWork := range []bool{false, true} {
		h := newHarness(t)
		h.reach(StateIdle)
		h.store.fail("PutClaim", errBoom)
		if err := h.handle(StreamTurnStart{Claim: h.token, NoWork: noWork}); !errors.Is(err, errBoom) {
			t.Errorf("no work %t: the start of a turn whose write failed answered %v, want %v", noWork, err, errBoom)
		}
	}
}
