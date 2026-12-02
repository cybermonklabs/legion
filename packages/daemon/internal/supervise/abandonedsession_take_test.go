package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A take a hold refused reached nobody, so the abandoned session is still owed to the fresh agent:
// the task waits for its next take, and the claim and the store both still record the sentence as
// untold. The take that is accepted is answered with it, and that acceptance is what marks it
// told, so the task after it is the task alone. A take of the same number sent again is answered
// the same text, sentence and all, and marks nothing again. Marking it where a take was refused
// instead would leave the first task the fresh session actually read without the branch, the
// handoffs and the sentence that says an older session existed at all (dispatch://INFRA-714).
func TestTakeRefusedLeavesTheAbandonedSessionStillToBeTold(t *testing.T) {
	h := newTakeHarness(t)
	refusal := h.abandonSession()
	h.registerFresh()
	h.manualTakes()
	base := len(h.prompts())

	// A turn of the fresh agent's own is running when the task arrives, so its take is refused.
	h.must(StreamTurnStart{Claim: h.token})
	h.must(RequestDeliver{Claim: h.token, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing."})
	h.wantRefused(HoldInTurn)
	if told, stored := h.claim().Abandoned.Told, h.store.load(h.token).Abandoned.Told; told || stored {
		t.Fatalf("after the refusal the claim records the abandonment told = %v and the store %v, want it untold in both: the take was refused", told, stored)
	}

	// The turn ends, the value is written again, and this time the take is accepted.
	h.must(StreamTurnEnd{Claim: h.token})
	taken := h.mustTake()
	for _, want := range []string{session, "abandoned", refusal, "legion/LEGION-209",
		"dispatch handoff-read --issue LEGION-209 --phase", handoffWordsClause()} {
		if !strings.Contains(taken, want) {
			t.Errorf("the accepted take's text does not name %q:\n%s", want, taken)
		}
	}
	h.wantAbandonedToldBy(h.pending().ID, "at the accepted take")
	if again := h.mustTake(); again != taken {
		t.Fatalf("the take sent again was answered %q, want the same text %q", again, taken)
	}
	h.wantPrompts(base + 2)
	h.wantAbandonedToldBy(h.pending().ID, "after the take sent again, which marks nothing again")

	// That task's turn is over, so the one after it is the task alone.
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})

	if next := h.mustTake(); next != "the next task" {
		t.Errorf("the task after the one the agent took is %q, want the task alone", next)
	}
}

// The abandoned session's sentence is told by the accepted take whose text carried it, by the rule
// the record of a let-go follows (accept), and the record names that take's delivery (ToldBy). A
// take a hold refused carried nothing: the fresh agent is in a turn of its own, so the abandonment
// is still untold, and the take after that turn's end carries it and tells it. A provider error
// then takes that take back: the error is a model call that failed, often the turn's first, so
// the telling goes back with the take (giveBackTake), and the take after the ladder's wait carries
// the session again and tells it again. Once that task's turn is over, the task after it is the
// task alone.
//
// The negative control is the give-back taken out of the provider error's take-back (takeBack's
// giveBackTake): the take after the wait is then answered with the task and the provider's note
// alone, and this test reads the missing session there.
func TestAnAbandonedSessionsSentenceIsToldAtTheAcceptedTake(t *testing.T) {
	h := newTakeHarness(t)
	refusal := h.abandonSession()
	h.registerFresh()
	h.manualTakes()
	says := []string{session, "abandoned", refusal, "legion/LEGION-209"}

	// A turn of the fresh agent's own is running when the task arrives, so its take is refused.
	h.must(StreamTurnStart{Claim: h.token})
	h.must(RequestDeliver{Claim: h.token, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing."})
	h.wantRefused(HoldInTurn)
	h.wantAbandonedToldBy("", "after the take a hold refused")

	h.must(StreamTurnEnd{Claim: h.token})
	first := h.mustTake()
	wantSays(t, first, says...)
	id := h.pending().ID
	h.wantAbandonedToldBy(id, "at the accepted take")

	// The take's turn ends in a provider error, which takes the take back.
	h.must(StreamTurnStart{Claim: h.token})
	h.errorTurn(ProviderError{Message: "overloaded_error", Status: 529})
	if p := h.pending(); p.ID != id || p.taken() {
		t.Fatalf("pending after the provider error = %+v, want the task %s taken back", p, id)
	}
	h.wantAbandonedToldBy("", "after the provider error took the take that told it back")

	h.advance(promptRetryDelay(1))
	again := h.mustTake()
	wantSays(t, again, says...)
	h.wantAbandonedToldBy(id, "at the take accepted after the ladder's wait")

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
	if next := h.mustTake(); next != "the next task" {
		t.Errorf("the task after the one whose take told the abandonment is %q, want the task alone", next)
	}
}

// The give-back of a take's telling is keyed on the take, not on the delivery, whose id stands
// across every take-back of its task. Take 1 carries the abandoned session's sentence; its turn
// starts and its process dies in it, so that turn ran the text and the telling stands. Take 2,
// made by the relaunched process, carries nothing of it, and is given back before its turn starts:
// its own process dies first. Take 3 must not tell the session again, since take 2 told nothing
// to give back (departure 11: told once).
//
// The negative control is the give-back keyed on the delivery's id alone (untell before this
// change): take 2's give-back then untells what take 1 told, and take 3 carries the sentence a
// second time.
func TestAbandonedSessionToldByACutOffTurnIsNotToldAgainWhenALaterTakeIsGivenBack(t *testing.T) {
	h := newTakeHarness(t)
	refusal := h.abandonSession()
	h.registerFresh()
	h.manualTakes()
	h.must(RequestDeliver{Claim: h.token, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing."})

	first := h.mustTake()
	wantSays(t, first, refusal)
	id := h.pending().ID
	h.wantAbandonedToldBy(id, "at take 1")
	h.must(StreamTurnStart{Claim: h.token})
	h.observe(runtime.Gone)
	h.wantAbandonedToldBy(id, "once take 1's turn was cut off")

	h.registerFresh()
	second := h.mustTake()
	wantSaysNot(t, second, refusal)
	h.observe(runtime.Gone)
	h.wantAbandonedToldBy(id, "once take 2, which carried nothing of it, was given back before its turn")

	h.registerFresh()
	third := h.mustTake()
	wantSaysNot(t, third, refusal)
	h.wantAbandonedToldBy(id, "at take 3")
}

// A take's give-back untells what that take told, which the take itself records
// (Delivery.TakeTold) and the store keeps with it, so a daemon restarted between the take and its
// give-back gives back what one that never stopped would. Take 1 carries the abandoned session's
// sentence; its turn starts and its process dies in it, so that turn ran the text and the telling
// stands. Take 2, made by the relaunched process, carries nothing of it. The daemon restarts, and
// take 2 is given back before its turn starts: its own process dies first. Nothing goes back to
// untold, and take 3 does not tell the session again (departure 11: told once). The other way
// round, a take that told the session, accepted before the restart and given back before its
// turn, gives the telling back, so the next take tells the session rather than lose it.
//
// The negative control is the restored machine reading the take's telling from the records that
// name the pending delivery (ToldBy is its id): take 2's give-back then untells what take 1 told,
// and take 3 carries the sentence a second time.
func TestTakeBackAfterADaemonRestartGivesBackOnlyWhatThatTakeTold(t *testing.T) {
	const task = "Continue Workflow. Issue: LEGION-209. Phase: implementing."
	// Why the claim records the session was left (abandonSession): the retry's own reason.
	refusal := "the retry asked for a new session"

	t.Run("a take that told nothing", func(t *testing.T) {
		h := newTakeHarness(t)
		h.abandonSession()
		h.registerFresh()
		h.manualTakes()
		h.must(RequestDeliver{Claim: h.token, Task: task})

		first := h.mustTake()
		wantSays(t, first, refusal)
		id := h.pending().ID
		h.must(StreamTurnStart{Claim: h.token})
		h.observe(runtime.Gone)
		h.wantAbandonedToldBy(id, "once take 1's turn was cut off")

		h.registerFresh()
		second := h.mustTake()
		wantSaysNot(t, second, refusal)

		h.restart()
		h.connect()
		h.observe(runtime.Gone)
		h.wantAbandonedToldBy(id, "once take 2, which carried nothing of it, was given back before its turn after the restart")

		h.registerFresh()
		third := h.mustTake()
		wantSaysNot(t, third, refusal)
		h.wantAbandonedToldBy(id, "at take 3")
	})

	t.Run("a take that told the session", func(t *testing.T) {
		h := newTakeHarness(t)
		h.abandonSession()
		h.registerFresh()
		h.manualTakes()
		h.must(RequestDeliver{Claim: h.token, Task: task})

		first := h.mustTake()
		wantSays(t, first, refusal)
		id := h.pending().ID

		h.restart()
		h.connect()
		h.observe(runtime.Gone)
		h.wantAbandonedToldBy("", "once take 1, which told it, was given back before its turn after the restart")

		h.registerFresh()
		second := h.mustTake()
		wantSays(t, second, refusal)
		h.wantAbandonedToldBy(id, "at take 2")
	})
}

func (h *takeHarness) abandonSession() string {
	h.t.Helper()
	h.reach(StateIdle)
	h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
	h.wantState(StateRetired)
	h.must(RequestRetry{Claim: h.token, FreshSession: true})
	return "the retry asked for a new session"
}

func (h *takeHarness) registerFresh() {
	h.t.Helper()
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(),
		Session: replacingSession, SessionFile: replacingSessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: replacingSession})
}
