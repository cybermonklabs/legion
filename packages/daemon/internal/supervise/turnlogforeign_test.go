package supervise

import "testing"

func TestTheTurnLogEndLineNamesNoDeliveryForATurnThatIsNoTasks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})

	p := h.claim().Pending
	if p == nil {
		t.Fatalf("the published task is not pending; state = %s", h.state())
	}
	if !p.ConfirmedAt.IsZero() {
		t.Fatalf("the task no card was taken of reads confirmed at %s; the turn below would be its own", p.ConfirmedAt)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	wantTurnLine(t, h, startedLine, h.generation(), "")

	h.must(StreamTurnEnd{Claim: testToken})
	wantTurnLine(t, h, endedLine, h.generation(), "")
}

func TestTheTurnLogEndLineNamesTheTaskATakeInItsTurnConfirmed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	delivery := h.pending().ID

	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.must(StreamTurnEnd{Claim: testToken})

	h.must(StreamTurnStart{Claim: testToken})
	h.must(RequestDeliver{Claim: testToken, Task: "the next task"})
	if p := h.claim().Pending; p == nil || p.ID == delivery || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the next task published and untaken", p)
	}
	h.must(StreamTurnEnd{Claim: testToken})

	starts, ends := h.records.of(startedLine), h.records.of(endedLine)
	if len(starts) != 2 || len(ends) != 2 {
		t.Fatalf("the log holds %d starts and %d ends, want two of each", len(starts), len(ends))
	}
	for i, start := range starts {
		if got, ok := start.attr("delivery"); ok {
			t.Fatalf("turn %d started naming delivery %v, want none: a start takes no task", i+1, got)
		}
	}
	if got, ok := ends[0].attr("delivery"); !ok || got.String() != delivery {
		t.Fatalf("the task's own turn ended naming %v (present %v), want %s, the task its take confirmed", got, ok, delivery)
	}
	if got, ok := ends[1].attr("delivery"); ok {
		t.Fatalf("the agent's own turn ended naming %v, want none: it took no card of a task", got)
	}
}
