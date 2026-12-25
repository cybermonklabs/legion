package supervise

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func TestARoleGrantDuringTheFirstPublishDeliversTheTaskWhenThatPublishIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var epoch atomic.Uint64
	h.m.deps.CurrentRoleGrant = func(context.Context, string) (string, uint64, error) {
		return session, epoch.Load(), nil
	}
	h.reach(StateReady)
	var calls atomic.Int32
	h.tasks.answerWith(func(taskPublish) (string, error) {
		if calls.Add(1) == 1 {
			return "", notify.ErrNoHolder
		}
		return session, nil
	})
	gate := h.tasks.holdPublishes()
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "row-1", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first publish", gate.entered)
	epoch.Store(1)
	if err := h.m.Handle(h.ctx, RoleGranted{Claim: h.token, Session: session, Epoch: 1}); err != nil {
		t.Fatal(err)
	}
	gate.release <- struct{}{}
	waitFor(t, "the publish after the granted role's first refusal", gate.entered)
	gate.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if sent := h.tasks.all(); len(sent) != 2 || sent[1].EventID == "" {
		t.Fatalf("publishes %+v, want the task delivered once the first publish was refused, with no probe", sent)
	}
}

func TestACommittedGrantWithNoWakeDeliversAfterReadyOvertakesTheFirstPublish(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	var epoch atomic.Uint64
	h.m.deps.CurrentRoleGrant = func(context.Context, string) (string, uint64, error) {
		if current := epoch.Load(); current != 0 {
			return session, current, nil
		}
		return "", 0, nil
	}
	var attempts atomic.Int32
	h.tasks.answerWith(func(taskPublish) (string, error) {
		if attempts.Add(1) == 1 {
			return "", notify.ErrNoHolder
		}
		if epoch.Load() == 0 {
			return "", notify.ErrNoHolder
		}
		return session, nil
	})
	gate := h.tasks.holdPublishes()
	delivery := RequestDeliver{Claim: h.token, ID: "row-1", Task: "implement the plan"}
	if err := h.m.Handle(h.ctx, delivery); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first publish while its no-holder answer is held", gate.entered)
	epoch.Store(1)
	if err := h.m.Handle(h.ctx, RequestReady{Claim: h.token, Generation: h.generation(), Session: session}); err != nil {
		t.Fatalf("setup: second ready during the first publish returned %v", err)
	}
	select {
	case <-gate.entered:
		t.Fatal("setup: the second ready started another publish before the first answer")
	default:
	}

	close(gate.release)
	h.settle(h.m)
	if sent := h.tasks.all(); len(sent) != 2 || sent[1].EventID == "" || sent[1].DedupeKey != delivery.ID {
		t.Fatalf("the committed grant and second ready left %+v; want a single stored retry of %s without a wake or probe",
			sent, delivery.ID)
	}
	if h.armed(TimerPublishRetry) {
		t.Fatal("the granted task left a publish retry timer")
	}
}

func TestAnUnresponsiveHolderRefusalArmsNoRetryAndLeavesTheTaskForTheAsk(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.tasks.answerWith(func(taskPublish) (string, error) {
		return "", fmt.Errorf("the listener refused the publish: %w", notify.ErrHolderUnresponsive)
	})
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "row-1", Generation: 7})
	h.tasks.answerWith(nil)
	h.wantPrompts(1)
	if h.armed(TimerPublishRetry) {
		t.Fatal("the publish retry is armed after an unresponsive holder refused the publish, want no timer")
	}
	p := h.pending()
	if asked, err := h.m.AskTask(h.ctx, h.claim(), p.Generation, p.Phase, nil); err != nil || asked.DeliveryID != "row-1" {
		t.Fatalf("the plugin's ask after the unresponsive-holder refusal = %+v, %v; want row-1", asked, err)
	}
}

func TestADeferredRefusalOfAnotherCopyIsRecordedWhenItsPublishIsDecided(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal error
		eventID string
	}{
		{name: "the publish stores another copy", eventID: "current-event"},
		{name: "the listener refuses the publish", refusal: notify.ErrNoHolder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := readyHarness(t)
			gate := h.tasks.holdPublishes()
			if tc.refusal != nil {
				h.tasks.answerWith(func(taskPublish) (string, error) { return "", tc.refusal })
			} else {
				h.tasks.storeNextAs(tc.eventID)
			}
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, ID: "current-task", Task: "implement the plan"}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the held publish", gate.entered)
			var kept *taskRefusal
			report := RequestTurnOutcome{Claim: h.token, Generation: h.claim().Generation, Sequence: 1,
				Refused: true, Unprompted: true, Carried: "previous-task", Message: "the previous turn was refused", waiting: &kept}
			if err := h.m.Handle(h.ctx, report); err != nil {
				t.Fatal(err)
			}
			if kept == nil {
				t.Fatal("the report must wait while the publication answer is held")
			}
			select {
			case <-kept.done:
				t.Fatal("the report was answered before the publication")
			default:
			}

			gate.release <- struct{}{}
			testwait.Returns(t, "the publication decision to finish", h.m.Wait)
			select {
			case <-kept.done:
			default:
				t.Fatal("the publication decision left the unrelated report waiting")
			}
			c := h.claim()
			if c.Pending == nil || c.Pending.ID != "current-task" || c.Pending.EventID != tc.eventID ||
				!c.Pending.ConfirmedAt.IsZero() || c.Pending.ProviderErrorRetries != 0 {
				t.Fatalf("the prior refusal altered the current delivery: %+v", c.Pending)
			}
			if len(c.TurnOutcomes) != 1 || c.TurnOutcomes[0].Generation != report.Generation ||
				c.TurnOutcomes[0].Sequence != report.Sequence || !c.TurnOutcomes[0].Refused ||
				c.LastRefusal() != report.Message || kept.answer.RefusedRun != 1 {
				t.Fatalf("the unrelated refusal must be recorded before answering, outcomes=%+v answer=%+v",
					c.TurnOutcomes, kept.answer)
			}
		})
	}
}

func TestATaskTurnTheHarnessEndedBeforeItsFirstRequestOffersTheTaskAgain(t *testing.T) {
	t.Parallel()
	for _, reportFirst := range []bool{true, false} {
		name := map[bool]string{true: "the report before the turn's end", false: "the report after the turn's end"}[reportFirst]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.silentTurns = true
			h.reach(StateReady)
			publishedTask(h, "row-1")
			h.must(StreamTurnStart{Claim: h.token})
			h.take()
			stopped := RequestTurnOutcome{Claim: h.token, Generation: h.claim().Generation, Sequence: 1, Refused: true,
				Message: "Oh My Pi ended this run with no reply and sent no provider request for it", Unprompted: true, Carried: "row-1"}
			if reportFirst {
				h.must(stopped)
				h.must(StreamTurnEnd{Claim: h.token})
			} else {
				h.must(StreamTurnEnd{Claim: h.token})
				h.must(stopped)
			}
			p := h.claim().Pending
			if p == nil || p.ID != "row-1" || !p.ConfirmedAt.IsZero() || !h.armed(TimerPromptRetry) {
				t.Fatalf("after %s the claim holds %+v, retry armed %t; want row-1 kept untaken on the provider-error ladder", name, p, h.armed(TimerPromptRetry))
			}
			if err := h.fireNow(TimerPromptRetry); err != nil {
				t.Fatal(err)
			}
			h.m.Wait()
			h.wantPrompts(2)
		})
	}
}
