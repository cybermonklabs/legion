package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The agent's take of the task the daemon gave it (its card, StreamCardTaken) tells the workflow
// the agent took it (Deps.TaskConfirmed): a root whose wait that untaken task held is decided at
// the pass that fact owes rather than at the next tick. Nothing else is told of: a turn that
// starts with no card of the task taken is no take, and tells no one.
func TestATurnThatTakesItsTaskTellsTheWorkflow(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	var confirmed []Claim
	h.deps.TaskConfirmed = func(c Claim) { confirmed = append(confirmed, c) }
	h.start(queuedClaim())
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "read the answer"})
	h.wantPrompts(1)
	if len(confirmed) != 0 {
		t.Fatalf("told of %d claims before any turn, want none", len(confirmed))
	}

	h.must(StreamTurnStart{Claim: testToken})
	if len(confirmed) != 0 {
		t.Fatalf("told of %d claims at a turn's start with no card taken, want none: a turn is no take", len(confirmed))
	}
	h.take()
	h.wantState(StateWorking)
	if len(confirmed) != 1 || confirmed[0].Token != testToken {
		t.Fatalf("told of %+v, want the one claim whose task was taken", confirmed)
	}
	if p := confirmed[0].Pending; p == nil || p.ConfirmedAt.IsZero() {
		t.Fatalf("told of pending %+v, want the confirmed delivery", p)
	}

	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
	if len(confirmed) != 1 {
		t.Fatalf("told of %d claims, want the one confirmation", len(confirmed))
	}
}

func TestATaskItsCardConfirmedIsNeverPublishedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		inTurn bool
	}{
		{"a card taken by the turn it starts", false},
		{"a card taken inside a turn that named no task", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, ID: "row-1", Task: "read the answer"})
			h.wantPrompts(1)
			if tc.inTurn {
				h.must(StreamTurnStart{Claim: testToken})
			}
			h.take()
			if p := h.pending(); p.ConfirmedAt.IsZero() {
				t.Fatalf("pending %+v after its card was taken, want it confirmed", p)
			}

			h.observe(runtime.Alive)
			h.must(StreamHello{Claim: h.token, Generation: h.generation()})
			h.observe(runtime.Alive)
			h.wantPrompts(1)

			h.must(StreamTurnEnd{Claim: testToken})
			h.observe(runtime.Alive)
			h.must(StreamHello{Claim: h.token, Generation: h.generation()})
			h.wantPrompts(1)
		})
	}
}
