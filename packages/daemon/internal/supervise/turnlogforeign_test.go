package supervise

import "testing"

// R6 of dispatch://INFRA-1132 binds both turn lines alike: each carries the claim, its generation
// and, where the turn is a task's, the delivery. A turn that is no task's names no delivery when
// it starts, and so it names none when it ends either, whatever the claim holds pending then.
//
// The path below is one a worker meets. A task is published to the agent and waits for the agent
// to take its card. The agent then starts a turn of its own — an Envoy notice, a person's steer —
// and takes no card of the task in it, so the start line names no delivery. An end line that
// named the task still waiting to be taken would give a reader pairing the two an end for a turn
// that never started, and a task read as run when it is not.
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

// The end line names the task a take in its own turn confirmed, or none, never what the claim
// holds pending when the turn ends (Machine.turnsDelivery, takeTask, endTurn): the claim can hold
// a task published to it while a turn that took no card of it runs, and a turn's identity goes
// with its end, so the turn after a task's names nothing of that task.
//
// The task's own turn starts naming nothing, since a start takes no task, and its end names the
// task its take confirmed. A turn of the agent's own then — a background task finishing, an Envoy
// notice, a person's steer — runs while the next task is published and waits for its take: its
// end names no delivery, neither the task the turn before took nor the one still waiting.
func TestTheTurnLogEndLineNamesTheTaskATakeInItsTurnConfirmed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	delivery := h.pending().ID

	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.must(StreamTurnEnd{Claim: testToken})

	// A turn of the agent's own, while the next task waits for its take.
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
