package supervise

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The ladder is exact and has no top step that ends it: 30 s, 60 s, 120 s, doubling to 10 minutes
// and never further apart than that, for as many turns as the provider keeps failing.
func TestAProviderErrorTurnKeepsItsTaskAndWritesItAgainOnAGrowingLadder(t *testing.T) {
	h := workingTakeClaim(t)
	takes := 1
	for attempt, wait := range []time.Duration{
		30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute,
		8 * time.Minute, 10 * time.Minute, 10 * time.Minute, 10 * time.Minute,
	} {
		h.errorTurn(ProviderError{Message: "overloaded_error", Status: 529})
		p := h.pending()
		if !p.ConfirmedAt.IsZero() || p.ProviderErrorRetries != attempt+1 {
			t.Fatalf("attempt %d: the task is %+v, want it untaken and counted %d retries", attempt+1, p, attempt+1)
		}
		if message := h.climbs(takes, wait); !strings.HasSuffix(message, providerErrorTaskText) {
			t.Fatalf("attempt %d's take was answered %q, want the task again", attempt+1, message)
		}
		takes++
	}
	if state := h.state(); state != StateWorking {
		t.Fatalf("the claim is %s after eight provider errors, want it still working its task", state)
	}
}

// A content filter's refusal carries no HTTP status at all, and the same session takes its task
// again: the plugin has already moved the session down its model chain, so the next take's turn
// goes to another model. Nothing is waited for first — the turn's report is the whole of what the
// decision reads — so the ladder's first step is armed in the same step the error arrives.
func TestAStatuslessRefusalIsTakenAgainOnTheLadder(t *testing.T) {
	h := workingTakeClaim(t)

	h.errorTurn(ProviderError{Message: "Refusal (reasoning_extraction): I will not help with that."})

	p := h.claim().Pending
	if p == nil || p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" {
		t.Fatalf("pending %+v, want the task kept, counted one retry, and carrying the sentence it goes behind", p)
	}
	h.climbs(1, 30*time.Second)
	if state := h.state(); state != StateWorking {
		t.Fatalf("the claim is %s, want it working the task it took again", state)
	}
}

// A question an older daemon queued as a task and kept on the provider-error ladder is dropped
// rather than taken again, for the round the claim is still in as for any other. This daemon
// restores the claim holding the ask, owed and untaken, with no wait armed for it, and the
// worker's next take is where the claim reads the ask (takeable). Taking it would put the older
// daemon's words in front of the worker again, words that can tell it that the end of its turn
// answers the round; the drop frees the slot, and the round's ask is the sweep's, on the role's
// topic.
func TestAQuestionTheLadderKeptForAnOlderDaemonIsDroppedRatherThanTakenAgain(t *testing.T) {
	h := newBareTakeHarness(t)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	owed := h.olderDaemonsAsk(testRound, olderDaemonsLadderStep)
	takes := len(h.prompts())
	if _, armed := h.m.timers[TimerPromptRetry]; armed {
		t.Fatal("the restored claim has a ladder wait armed; the wait was the older daemon's timer")
	}

	// The daemon's next observation of the live process is the worker's next chance to take.
	h.observe(runtime.Alive)

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim holds %+v, want the older daemon's question %s dropped", *p, owed.ID)
	}
	h.wantDropped()
	h.wantPrompts(takes)
	if d, ok := h.store.delivery(testToken); ok {
		t.Errorf("the store holds %+v, want the dropped question's row gone", d)
	}
	h.wantRound(testRound)

	h.openUpdate(testRound, testReasons)

	h.wantPrompts(takes)
	if p := h.claim().Pending; p != nil {
		t.Errorf("pending after the sweep's next post = %+v, want nothing: the machine queues no ask of %s", *p, testRound)
	}
}

// The sentence the next take's text carries is built from structured fields alone. A refusal's
// own explanation is itself refused when it is sent back
// (dispatch://INFRA-956/artifact/cause-evidence-md), so none of the provider's words are in it.
func TestTheTakeAfterAProviderErrorNamesTheStatusAndNoProviderText(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result ProviderError
		// contains is what the sentence says, and written is the provider's own text, which no
		// take's text may carry.
		contains string
		written  string
	}{
		{
			name:     "an error with a status names it",
			result:   ProviderError{Message: "Overloaded: upstream capacity is gone", Status: 529},
			contains: "a provider error (HTTP 529)",
			written:  "upstream capacity is gone",
		},
		{
			name:     "an error with none names only that the provider failed",
			result:   ProviderError{Message: "Refusal (reasoning_extraction): I will not help you extract that."},
			contains: "a provider error.",
			written:  "I will not help you extract that.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := workingTakeClaim(t)

			h.errorTurn(tc.result)
			message := h.climbs(1, 30*time.Second)

			if !strings.Contains(message, tc.contains) {
				t.Errorf("the take's text is %q, want it to name %q", message, tc.contains)
			}
			if !strings.HasSuffix(message, "\n\n"+providerErrorTaskText) {
				t.Errorf("the take's text is %q, want the task itself behind the sentence", message)
			}
			if strings.Contains(message, tc.written) {
				t.Errorf("the take's text carries the provider's own text %q: %q", tc.written, message)
			}
		})
	}
}

// A claim whose retry restarts no phase keeps the task the ladder kept: that retry relaunches
// this same claim, whose worker takes what the claim kept (table.go's retry), and nothing else
// ever gives the task again, because the outbox row that gave it is recorded on the claim
// (Claim.DeliveredRows). An architect is such a claim.
func TestAnArchitectsStopKeepsTheTaskTheLadderKeptAndItIsTakenAfterTheRetry(t *testing.T) {
	h := workingTakeClaimOf(t, subArchitectClaim())
	h.errorTurn(ProviderError{Message: "overloaded_error", Status: 529})
	owed := h.pending()

	h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})

	h.wantState(StateRetired)
	p := h.pending()
	if p.ID != owed.ID || p.Task != owed.Task {
		t.Fatalf("the stopped architect holds %+v, want the task %s it owes: no retry of its outbox row gives it again", p, owed.ID)
	}
	if p.ProviderErrorRetries != owed.ProviderErrorRetries || p.Number != owed.Number || p.taken() {
		t.Errorf("the task is %+v, want the step of the ladder it stood at, and the take the worker made of it: %+v", p, owed)
	}
	if d, ok := h.store.delivery(h.token); !ok || d.ID != owed.ID {
		t.Fatalf("the store holds %+v (%t) for the stopped claim, want the owed task %s", d, ok, owed.ID)
	}
	h.wantPrompts(1)

	h.must(RequestAskedRetry{Claim: h.token, By: SuspendedByOperator})
	h.relaunched()

	again := h.wantPrompts(2)[1]
	if again.DeliveryID != owed.ID || !strings.HasSuffix(again.Message, providerErrorTaskText) {
		t.Errorf("the take after the retry = %+v, want the owed task %s", again, owed.ID)
	}
}

// The window the task the ladder kept is in once its take is accepted and before the turn it
// starts: the take holds it, and its turn is still to come. The ladder's own wait went when the
// timer fired, so nothing but this decides it. The task is in the worker's hands there, so a
// newer task waits behind it (ErrDeliveryPending): a task replaced in that window would be one
// the worker is about to run with nothing left to record its turn.
func TestANewerTaskDoesNotReplaceTheLaddersTaskWhoseTakeWasAccepted(t *testing.T) {
	h := workingTakeClaim(t)
	h.errorTurn(ProviderError{Message: "overloaded_error", Status: 529})
	owed := h.pending()
	h.advance(30 * time.Second)
	retaken := h.wantPrompts(2)[1]
	if retaken.DeliveryID != owed.ID {
		t.Fatalf("the take after the ladder's wait = %+v, want the owed task %s", retaken, owed.ID)
	}
	if p := h.pending(); !p.awaitsStart() {
		t.Fatalf("the owed task is %+v, want its take accepted and its turn still to come", p)
	}

	err := h.handle(RequestDeliver{Claim: testToken, Task: "test the change", Phase: phase.Testing, Generation: 8, Entry: 2})

	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("the newer task was answered %v, want it refused: the task it would replace is in the agent's hands", err)
	}
	if p := h.pending(); p.ID != owed.ID {
		t.Fatalf("pending %+v, want the owed task %s, whose text the agent has", p, owed.ID)
	}
	h.wantPrompts(2)

	h.must(StreamTurnStart{Claim: testToken})

	if p := h.pending(); p.ID != owed.ID || p.ConfirmedAt.IsZero() {
		t.Errorf("the turn confirmed %+v, want the owed task %s it was started for", p, owed.ID)
	}
}
