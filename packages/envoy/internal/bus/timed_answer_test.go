package bus

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const timedAnswerReadLate = time.Second

const timedAnswerHold = 500 * time.Millisecond

// A timed send's answer carries the moment the stream's answer reached the bus, not the moment the
// send began nor the moment its caller read it: each of the window's three timed sends, whose
// answer the server's relay holds half a second and which is read a second after the relay let
// the answer through, carries an At no earlier than that release and well before the read; a
// RequestAt whose inbox cleanup after the settling reply is held carries an At from before that
// hold; and a send refused before anything waits answers at once with that moment.
func TestATimedAnswerCarriesTheTimeTheStreamAnswered(t *testing.T) {
	// Not parallel: each row holds its answer and reads it late on the wall clock, judging At by both.
	server, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	envelope := func(topic, id string) contracts.Envelope {
		return contracts.Envelope{
			EventID: id, Source: "dispatch", SourceEventID: id, Topic: topic, DedupeKey: id, IssuedAt: contracts.NowMillis(),
		}
	}
	const topic = "notifications.dispatch.issue.T-1.message.created"
	const agent = "notifications.agent.timed-answer"
	for _, row := range []struct {
		name string
		send func(w *window) <-chan Answer
	}{
		{"PublishAsyncAt", func(w *window) <-chan Answer {
			return w.PublishAsyncAt(envelope(topic, "timed-publish"))
		}},
		{"PublishStoredAsyncAt", func(w *window) <-chan Answer {
			return w.PublishStoredAsyncAt(topic, envelope(topic, "timed-stored"), "timed-stored-msg")
		}},
		{"RequestAt", func(w *window) <-chan Answer {
			return w.RequestAt(agent, envelope(agent, "timed-request"),
				RequestOptions{MsgID: ForwardMsgID("timed-request", agent), Timeout: 10 * time.Second})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := client.WindowUntil(nil).(*window)
			release := server.FreezeReplies(t)
			sent := time.Now()
			answer := row.send(w)
			time.Sleep(timedAnswerHold)
			released := time.Now()
			release()
			time.Sleep(timedAnswerReadLate)
			read := time.Now()
			got := testwait.Receive(t, "the send's timed answer", answer)
			if got.Err != nil {
				t.Fatalf("the send answered %v, want acknowledged", got.Err)
			}
			if got.At.Before(released) || read.Sub(got.At) < timedAnswerReadLate/2 {
				t.Fatalf("the answer read at %s carries At %s, %s after the send at %s; the relay let the stream's answer through at %s, %s after the send: want the answer's arrival, no earlier than that and well before the read",
					read.Format(time.RFC3339Nano), got.At.Format(time.RFC3339Nano), got.At.Sub(sent), sent.Format(time.RFC3339Nano),
					released.Format(time.RFC3339Nano), released.Sub(sent))
			}
		})
	}
	t.Run("RequestAt with its inbox cleanup held", func(t *testing.T) {
		w := client.WindowUntil(nil).(*window)
		var held time.Time
		hold := func() {
			held = time.Now()
			time.Sleep(timedAnswerReadLate)
		}
		w.requestRepliesEnding.Store(&hold)
		got := testwait.Receive(t, "the held request's timed answer", w.RequestAt(agent, envelope(agent, "timed-held"),
			RequestOptions{MsgID: ForwardMsgID("timed-held", agent), Timeout: 10 * time.Second}))
		if got.Err != nil {
			t.Fatalf("the request answered %v, want acknowledged", got.Err)
		}
		if held.IsZero() || !got.At.Before(held) {
			t.Fatalf("the request's answer carries At %s, its inbox cleanup was held from %s: want the reply's moment, before the hold",
				got.At.Format(time.RFC3339Nano), held.Format(time.RFC3339Nano))
		}
	})
	t.Run("a send refused before anything waits", func(t *testing.T) {
		w := client.WindowUntil(func() time.Time { return time.Now().Add(-time.Minute) })
		timed := w.(TimedSender)
		before := time.Now()
		answer := timed.PublishAsyncAt(envelope(topic, "timed-refused"))
		after := time.Now()
		select {
		case got := <-answer:
			if !errors.Is(got.Err, ErrWindowDeadline) || got.At.Before(before) || got.At.After(after) {
				t.Fatalf("a send past the window's deadline answered %v at %s, want ErrWindowDeadline at its refusal, between %s and %s",
					got.Err, got.At.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano))
			}
		default:
			t.Fatal("a send past the window's deadline had no answer when it returned")
		}
	})
}

func TestAStoredAckKeepsTheSuccessfulReplyTimeBeforeItsHandoff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		duplicate, noStream bool
		wantSends           int
	}{
		{name: "fresh", wantSends: 1},
		{name: "duplicate", duplicate: true, wantSends: 2},
		{name: "no stream then stored", noStream: true, wantSends: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, counted := countedClient(t)
			item := contracts.Envelope{
				EventID: "stored-ack-time", Source: "agent",
				Topic: "notifications.agent.stored-ack-time", DedupeKey: "stored-ack-time",
			}
			if row.duplicate {
				if _, err := client.PublishAckWithin(testwait.Context(t), item); err != nil {
					t.Fatalf("store the first copy: %v", err)
				}
			}
			counted.off.Store(row.noStream)
			var returned time.Time
			counted.after = func(n int, err error) {
				if row.noStream && n == 1 && errors.Is(err, nats.ErrNoStreamResponse) {
					counted.off.Store(false)
				}
				if err == nil {
					returned = time.Now()
				}
			}
			held := make(chan time.Time, 1)
			release := make(chan struct{})
			var releaseOnce sync.Once
			t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
			hold := func() {
				held <- time.Now()
				<-release
			}
			client.storedReplyTaken.Store(&hold)
			type answer struct {
				ack StoredAck
				err error
			}
			answered := make(chan answer, 1)
			ctx := testwait.Context(t)
			go func() {
				ack, err := client.PublishAckWithin(ctx, item)
				answered <- answer{ack: ack, err: err}
			}()
			handoff := testwait.Receive(t, "the successful stored reply before its handoff", held)
			select {
			case got := <-answered:
				t.Fatalf("the publish answered %+v, %v while its reply handoff was held", got.ack, got.err)
			default:
			}
			releaseOnce.Do(func() { close(release) })
			got := testwait.Receive(t, "the stored acknowledgement after releasing its handoff", answered)
			if got.err != nil || got.ack.Sequence == 0 || got.ack.Duplicate != row.duplicate || got.ack.Resent {
				t.Fatalf("the stored publish answered %+v, %v; want a sequence, duplicate=%t and no ambiguous resend",
					got.ack, got.err, row.duplicate)
			}
			if returned.IsZero() || got.ack.At.Before(returned) || got.ack.At.After(handoff) {
				t.Fatalf("the stored acknowledgement has At %s, the successful publish returned at %s and its handoff was held at %s; want the successful reply's time before the hold",
					got.ack.At.Format(time.RFC3339Nano), returned.Format(time.RFC3339Nano), handoff.Format(time.RFC3339Nano))
			}
			if sent := counted.messages(); len(sent) != row.wantSends {
				t.Fatalf("the stored publish sent %d requests (%v), want %d", len(sent), sent, row.wantSends)
			}
		})
	}
}
