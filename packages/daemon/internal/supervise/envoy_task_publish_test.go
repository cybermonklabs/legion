package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify"
)

func TestTaskPublishRetriesUnchargedHolderRefusalsBeforeTheSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.tasks.answerWith(func(taskPublish) (string, error) { return "", notify.ErrNoHolder })
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "row-1", Generation: 7})
	h.wantPrompts(1)

	h.tasks.answerWith(func(taskPublish) (string, error) { return "another-session", nil })
	h.advance(time.Second - time.Nanosecond)
	h.wantPrompts(1)
	h.advance(time.Nanosecond)
	h.wantPrompts(2)

	h.tasks.answerWith(nil)
	h.advance(2*time.Second - time.Nanosecond)
	h.wantPrompts(2)
	h.advance(time.Nanosecond)
	h.wantPrompts(3)
	h.wantBudgets(Budgets{})
	if p := h.pending(); p.EventID == "" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task published to the claim's session but not yet taken", p)
	}
}

func TestTaskPublishRetryStopsDoublingAtTheProbeIntervalAndResets(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	noHolder := func(taskPublish) (string, error) { return "", notify.ErrNoHolder }
	h.tasks.answerWith(noHolder)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "row-1", Generation: 7})
	for i, after := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, testProbe, testProbe} {
		h.advance(after - time.Nanosecond)
		h.wantPrompts(i + 1)
		h.advance(time.Nanosecond)
		h.wantPrompts(i + 2)
	}
	h.wantBudgets(Budgets{})

	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	h.wantState(StateSuspended)
	h.advance(testProbe)
	h.wantPrompts(8)
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	h.reach(StateReady)
	h.wantPrompts(9)

	h.tasks.answerWith(nil)
	h.advance(time.Second)
	h.wantPrompts(10)
	h.tasks.answerWith(noHolder)
	h.advance(testRPC)
	h.wantPrompts(11)
	h.advance(time.Second)
	h.wantPrompts(12)
	h.wantBudgets(Budgets{PromptFailures: 1})
}

func TestARepeatRecoversTheStoredCardAfterALostPublishAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		cardBeforeRepeat bool
	}{
		{name: "card before the repeat answer", cardBeforeRepeat: true},
		{name: "card after the repeat answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			h.tasks.loseNextStoredAnswer(errBoom)
			event := publishedTask(h, "row-1")
			if p := h.pending(); p.EventID != "" || p.SendFailures != 1 {
				t.Fatalf("pending %+v after the lost answer, want one failure and no known event id", p)
			}
			h.wantBudgets(Budgets{})
			finish := beginUnknownPublishRepeat(h, "row-1")
			take := StreamCardTaken{Claim: h.token, EventID: event}
			if tc.cardBeforeRepeat {
				if err := h.m.Handle(h.ctx, take); err != nil {
					t.Fatal(err)
				}
				wantTaskUnsettled(h, "row-1", false, "the card before its event id was known")
			}

			finish()
			if sent := h.tasks.all(); len(sent) != 2 || sent[1].DedupeKey != "row-1" ||
				!sent[1].Answer.Duplicate || sent[1].Answer.EventID != event || sent[1].EventID != "" {
				t.Fatalf("publishes %+v, want the take bound to repeat the first publish and learn %q without storing another message", sent, event)
			}
			if !tc.cardBeforeRepeat {
				h.must(take)
			}
			wantTaskUnsettled(h, "row-1", true, "the stored card and the repeat's answer")

			h.must(StreamAnswered{Claim: h.token, Generation: h.generation(), Model: "test/model", StopReason: "stop"})
			h.must(StreamTurnEnd{Claim: h.token})
			wantTaskSettled(h, "row-1", "the terminal end of the turn that took the stored card")
			h.wantBudgets(Budgets{})
			h.wantPrompts(2)
		})
	}
}

func TestAnAgainPublishCanStillBeTakenByItsEarlierCard(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: h.token, Task: queuedTask, ID: "row-1", Generation: 7, News: []byte(queuedNews)})
	first := h.tasks.eventOf("row-1")
	if first == "" {
		t.Fatal("the first publish stored no message")
	}
	h.advance(testRPC)
	h.advance(testRPC)
	sent := h.tasks.all()
	if len(sent) != 3 || !sent[1].Answer.Duplicate || sent[2].EventID == "" || sent[2].EventID == first {
		t.Fatalf("publishes %+v, want the repeat to be followed by an again copy of its own", sent)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamCardTaken{Claim: h.token, EventID: first})
	wantTaskUnsettled(h, "row-1", true, "the take of the earlier card after renewal")
	if p := h.pending(); string(p.Carried) != queuedNews {
		t.Fatalf("the earlier card credited %s, want the news from its publish", p.Carried)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	wantTaskSettled(h, "row-1", "the end of the turn that took the earlier card")
	if got := sent[2].DedupeKey; got != "row-1.again."+first {
		t.Fatalf("the again copy used key %q, want it named separately from a take-back key for %s", got, first)
	}
}

func TestTaskPublishKeepsTheWorkerContextWithoutAnRPCDeadline(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	publishedTask(h, "row-1")
	if deadline := h.tasks.all()[0].Deadline; !deadline.IsZero() {
		t.Fatalf("the publisher context has deadline %v, want the worker context without a worker RPC bound", deadline)
	}
}
