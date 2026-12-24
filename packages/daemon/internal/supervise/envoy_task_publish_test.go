package supervise

import (
	"testing"
	"time"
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
