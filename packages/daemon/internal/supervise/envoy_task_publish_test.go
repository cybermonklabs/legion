package supervise

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify"
)

func TestTaskPublishKeepsTheWorkerContextWithoutAnRPCDeadline(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	publishedTask(h, "row-1")
	if deadline := h.tasks.all()[0].Deadline; !deadline.IsZero() {
		t.Fatalf("the publisher context has deadline %v, want the worker context without a worker RPC bound", deadline)
	}
}

func TestAnUnknownPublishOutcomeIsRetriedUnderTheSameKeyAndEnvoyKeepsOneMessage(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.tasks.loseNextStoredAnswer(errBoom)
	event := publishedTask(h, "row-1")
	if p := h.pending(); p.EventID != "" || p.SendFailures != 1 {
		t.Fatalf("pending %+v after the lost answer, want one failure and no known event id", p)
	}
	h.advance(time.Second - time.Nanosecond)
	h.wantPrompts(1)
	h.advance(time.Nanosecond)

	sent := h.tasks.all()
	if len(sent) != 2 || sent[1].DedupeKey != sent[0].DedupeKey || sent[1].Payload["delivery_id"] != "row-1" {
		t.Fatalf("publishes %+v, want one retry of row-1 under the first publish's key", sent)
	}
	if !sent[1].Answer.Duplicate || sent[1].Answer.EventID != event || sent[1].EventID != "" {
		t.Fatalf("the retry was answered %+v storing %q, want the stored copy %q and no second message", sent[1].Answer, sent[1].EventID, event)
	}
	if p := h.pending(); p.EventID != event {
		t.Fatalf("pending %+v after the retry, want the stored event %q", p, event)
	}
	h.advance(time.Minute)
	h.wantPrompts(2)

	h.must(StreamCardTaken{Claim: h.token, EventID: event})
	wantTaskUnsettled(h, "row-1", true, "the take of the one stored card")
}

func TestADefiniteRefusalAfterAnUnknownOutcomeArmsNoRetryAndLeavesTheTaskForTheAsk(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.tasks.loseNextStoredAnswer(errBoom)
	publishedTask(h, "row-1")
	failPublishes(h, notify.ErrNoHolder)
	h.advance(time.Second)
	h.wantPrompts(2)
	if h.armed(TimerPublishRetry) {
		t.Fatal("the publish retry is armed again after the listener refused the retry, want no timer: a refusal is no transport silence")
	}
	p := h.pending()
	if asked, err := h.m.AskTask(h.ctx, h.claim(), p.Generation, p.Phase, nil); err != nil || asked.DeliveryID != "row-1" {
		t.Fatalf("the plugin's ask after the refusal = %+v, %v; want row-1", asked, err)
	}
}

func TestAWrongHolderAnswerLeavesTheTaskForThePluginsAsk(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.tasks.answerWith(func(taskPublish) (string, error) { return "ses_other", nil })
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "row-1", Generation: 7})
	h.tasks.answerWith(nil)
	h.wantPrompts(1)
	if h.armed(TimerPublishRetry) {
		t.Fatal("the publish retry is armed after a wrong-holder answer, want no timer")
	}
	p := h.pending()
	if asked, err := h.m.AskTask(h.ctx, h.claim(), p.Generation, p.Phase, nil); err != nil || asked.DeliveryID != "row-1" {
		t.Fatalf("the plugin's ask after the wrong-holder answer = %+v, %v; want row-1", asked, err)
	}
}

func TestATurnThatTookTheCardAndGotNoAnswerRetiresTheTaskWithoutPublishingItAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.silentTurns = true
	h.reach(StateReady)
	publishedTask(h, "row-1")
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.must(StreamTurnEnd{Claim: h.token})
	if h.armed(TimerPromptRetry) {
		t.Fatal("the provider-error wait is armed after a turn that took the card ended with no recorded provider error, want none")
	}
	h.advance(time.Hour)
	h.wantPrompts(1)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim holds %+v after the turn that took the card ended with no recorded provider error, want the task retired", p)
	}
}

func TestLaterCardsDoNotLoseTheTasksCardBeforeTheRetryIsAnswered(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.tasks.loseNextStoredAnswer(errBoom)
	event := publishedTask(h, "row-1")
	h.must(StreamCardTaken{Claim: h.token, EventID: event})
	for i := range 9 {
		h.must(StreamCardTaken{Claim: h.token, EventID: fmt.Sprintf("other-%d", i)})
	}
	h.advance(time.Second)
	if p := h.pending(); p.ConfirmedAt.IsZero() || p.EventID != event {
		t.Fatalf("pending %+v once the retry was answered, want row-1 confirmed by its card %q", p, event)
	}
}
