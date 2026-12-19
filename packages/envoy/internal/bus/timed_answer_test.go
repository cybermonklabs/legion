package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// timedAnswerReadLate is how long a row waits after a send's answer has surely come before it
// reads it, and how long it holds a request's inbox cleanup.
const timedAnswerReadLate = time.Second

// timedAnswerHold is how long a row keeps the stream's answer to its send in the server's relay
// (testnats.Server.FreezeReplies) before it lets it through to the client.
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
			// The relay holds what the server sends from before the send, so the stream's answer,
			// which the server writes only once the send has reached it, waits there until released.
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
