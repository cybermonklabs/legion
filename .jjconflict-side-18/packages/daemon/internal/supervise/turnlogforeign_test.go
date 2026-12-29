package supervise

import "testing"

func TestTheTurnLogEndLineNamesNoDeliveryForATurnThatIsNoTasks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	delivery := h.pending().ID

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: delivery, Error: "the provider rejected the prompt"})
	p := h.claim().Pending
	if p == nil {
		t.Fatalf("the refused task is not pending; state = %s", h.state())
	}
	if !p.ConfirmedAt.IsZero() {
		t.Fatalf("the task sent back unread reads confirmed at %s; the turn below would be its own", p.ConfirmedAt)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	wantTurnLine(t, h, startedLine, h.generation(), "")

	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	wantTurnLine(t, h, endedLine, h.generation(), "")
}

func TestTheTurnLogEndLineNamesWhatItsOwnStartLineNamed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	delivery := h.pending().ID

	h.must(StreamTurnStart{Claim: testToken})
	h.mustQuiet(StreamTurnEnd{Claim: testToken})

	p := h.claim().Pending
	if p == nil || p.ConfirmedAt.IsZero() || !h.m.resultPending() {
		t.Fatalf("the task is not still in the worker's hands: pending %+v, state %s", p, h.state())
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	h.mustQuiet(StreamTurnEnd{Claim: testToken})

	starts, ends := h.records.of(startedLine), h.records.of(endedLine)
	if len(starts) != 2 || len(ends) != 2 {
		t.Fatalf("the log holds %d starts and %d ends, want two of each", len(starts), len(ends))
	}
	for i := range starts {
		start, started := starts[i].attr("delivery")
		end, ended := ends[i].attr("delivery")
		if started != ended || (started && start.String() != end.String()) {
			t.Fatalf("turn %d started naming delivery %v (present %v) and ended naming %v (present %v)",
				i+1, start, started, end, ended)
		}
	}
	if start, ok := starts[0].attr("delivery"); !ok || start.String() != delivery {
		t.Fatalf("the task's own turn started naming %v (present %v), want %s", start, ok, delivery)
	}
}
