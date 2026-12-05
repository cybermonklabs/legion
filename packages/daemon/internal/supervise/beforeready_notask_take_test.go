package supervise

import "testing"

// A take claim's turn can end before its agent says ready while the claim holds no numbered
// task yet: a restart, or a registration under a plugin that takes tasks, before the record has
// queued anything. The machine cannot number that end either (turnEndedBeforeReady loses the
// count for every claim that keeps take bookkeeping, keepsTakeBookkeeping), so the late report of
// that run, which names no task, must not move the turn of a take accepted after the ready.
//
// The negative control: turnEndedBeforeReady losing the count only for a numbered row keeps the
// count known with that end uncounted, and the late report then takes the take's turn back while
// that turn runs.
func TestARunEndedBeforeReadyWithNoTaskQueuedGivesALaterTakeNothingBack(t *testing.T) {
	t.Parallel()
	h := newTakeHarnessOf(t, queuedClaim(), currentPlugin)
	h.manualTakes()
	h.reach(StateRegistered)
	h.mustQuiet(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the first task"})
	h.mustTake()
	h.must(StreamTurnStart{Claim: h.token})

	if err := h.reportTurn(0, nil); err != nil {
		t.Fatalf("report the run before ready with no task: %v", err)
	}

	if p := h.pending(); !p.startRecorded() {
		t.Fatalf("after the late report of the run before ready the task is %+v, want its take's turn still started", p)
	}
	if lines := h.logs.lines(notTheTakesTurnLine); len(lines) != 0 {
		t.Fatalf("logged %q, want no turn given back by the report of the run before ready", lines)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending %+v after the take's turn was reported, want its task finished", p)
	}
	h.wantFinishedOnce(finishedByReport)
}
