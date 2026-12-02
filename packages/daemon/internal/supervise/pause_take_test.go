package supervise

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// owePauseStop leaves h's machine owing pause 7's stop, as a daemon whose stop transaction failed
// holds it (owedClaimWrite.stops).
func owePauseStop(h *takeHarness) {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	h.m.owedWrite = &owedClaimWrite{stops: []PauseStop{{Pause: 7}}}
}

// A pause's hold over a claim whose take's turn ends before the turn-outcome report waits for that
// report rather than stopping the claim at the turn's end (reportwait.go, takePhase):
// a provider's refusal the report names takes the task back under its number for another take
// (providerErrored), and the stop that follows keeps it and owes the role a launch for it, while
// the ladder that would write its value again writes nothing. Stopped at the turn's end, the claim
// left the task taken with no report to come: the role lost the task the provider refused (check
// k1 of dispatch://INFRA-3759, role D). The worker's plugin is at TaskTakeContract (currentPlugin),
// whose report alone finishes a take's task: an older plugin's end frame finishes it, and the hold
// then runs at the turn's end with nothing to wait for.
func TestAPauseHoldWaitsForTheTurnsReportAndKeepsATaskAProviderRefused(t *testing.T) {
	h, flag, stops := pauseTakeHarness(t, queuedClaim(), currentPlugin)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: providerErrorTaskText})
	h.must(StreamTurnStart{Claim: h.token})
	number := h.pending().Number
	flag.set(7)
	if err := h.handle(pauseStop(h.token, 7)); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the pause's stop of a claim in a turn = %v, want it held", err)
	}

	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	stops.wantStops(t)
	h.wantCalls("Suspend", 0)

	if err := h.reportTurn(number, &ProviderError{Status: 529, Message: "overloaded_error", Retryable: true}); err != nil {
		t.Fatalf("the report of the turn the provider refused: %v", err)
	}

	h.wantState(StateSuspended)
	h.wantCalls("Suspend", 1)
	stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7, LaunchOwed: true}, landed: true})
	if stored, held := h.store.delivery(h.token); !held || stored.Task != providerErrorTaskText || !stored.ConfirmedAt.IsZero() {
		t.Fatalf("the stored task is %+v (held %v), want the refused task back unconfirmed", stored, held)
	}
	if p := h.claim().Pending; p == nil || p.Task != providerErrorTaskText {
		t.Fatalf("the stopped claim holds %+v, want the task the provider refused", p)
	}
	h.advance(promptRetryDelay(1))
	h.wantPrompts(1)
}

// No task is taken by a role but the controller while the project is paused (decision 8): the
// task waits pending, its take refused. The resume's event writes its value again (decision 22),
// once the flag is cleared, and the worker takes it.
func TestNoTaskIsTakenWhilePausedButTheControllersAndTheResumeOffersIt(t *testing.T) {
	t.Run("a phase worker's task waits for the resume", func(t *testing.T) {
		h, flag, _ := pauseTakeHarness(t, queuedClaim())
		h.reach(StateReady)
		flag.set(7)

		h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})

		h.wantPrompts(0)
		if p := h.pending(); !p.ConfirmedAt.IsZero() || p.Task != "implement the plan" {
			t.Fatalf("the claim holds %+v, want the task pending and untaken", p)
		}
		h.must(IssueTurnEnded{Claim: h.token})
		h.wantPrompts(0)

		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})

		h.wantPrompts(1)
	})

	t.Run("the controller's task goes", func(t *testing.T) {
		controller := Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}
		h, flag, _ := pauseTakeHarness(t, controller)
		h.reach(StateReady)
		flag.set(7)

		h.must(RequestDeliver{Claim: h.token, Task: "look at the project"})

		h.wantPrompts(1)
	})
}

// A provider error's report while a pause's stop is owed moves nothing of the task until the
// stop's transaction lands. The report's own write of the claim comes first (turnOutcome's
// persist) and is that transaction, as every write that settles the mark is while a stop is owed
// (putStops); so is the take-back's and the ladder's write that would follow it
// (putClaimAndPendingOwed). While the transaction fails the report is refused, marked unapplied,
// and the take stands: no write of the claim lands without the pause's records. The producer's
// report sent again, once the transaction lands, lands the stop at its decision's repair, with the
// task still taken, and then takes the task back to the ladder.
func TestAProviderErrorsReportWrittenThroughAFailingPauseStopMovesNothingUntilItLands(t *testing.T) {
	h, flag, stops := pauseTakeHarness(t, queuedClaim(), currentPlugin)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: providerErrorTaskText})
	h.must(StreamTurnStart{Claim: h.token})
	flag.set(7)
	owePauseStop(h)
	stops.failNext(100, brokenConnection())
	task, number := h.pending().ID, h.pending().Number
	refused := &ProviderError{Status: 529, Message: "overloaded_error", Retryable: true}

	_ = h.handleQuiet(StreamTurnEnd{Claim: h.token}) // its own claim write goes through the failing stop
	if err := h.reportTurn(number, refused); err == nil {
		t.Fatal("the provider error's report whose write went through the failing stop returned no error")
	}

	stored, held := h.store.delivery(h.token)
	if !held || stored.ID != task || stored.ProviderErrorRetries != 0 || stored.ConfirmedAt.IsZero() {
		t.Fatalf("the stored task is %+v (held %v), want the take of %s standing: the refused report moved nothing", stored, held, task)
	}
	if owed := h.owedStopsNow(); !slices.Equal(owed, []PauseStop{{Pause: 7}}) {
		t.Fatalf("the machine owes %+v after the refused report, want pause 7's stop still owed", owed)
	}

	stops.failNext(0, nil)
	h.repeatReport(RequestTurnOutcome{Claim: h.token, Generation: h.generation(),
		Sequence: h.worker.sequence, Task: number, ProviderError: refused})

	calls := stops.made()
	last := calls[len(calls)-1]
	if !last.landed || last.stop.Pause != 7 || last.claim.Pending == nil || last.claim.Pending.ID != task {
		t.Fatalf("the repair's stop was %+v landed %v carrying %+v, want pause 7's carrying the task %s",
			last.stop, last.landed, last.claim.Pending, task)
	}
	if owed := h.owedStopsNow(); len(owed) != 0 {
		t.Fatalf("the machine still owes %+v after the repair landed", owed)
	}
	stored, held = h.store.delivery(h.token)
	if !held || stored.ProviderErrorRetries != 1 || !stored.ConfirmedAt.IsZero() {
		t.Fatalf("the stored task is %+v (held %v), want it taken back and counted one send", stored, held)
	}
}
