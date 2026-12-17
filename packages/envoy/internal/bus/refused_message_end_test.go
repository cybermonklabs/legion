package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The stream stores a refused_message_end event on its lane, and a consumer whose filter is the
// widest the stream offers a consumer (StreamSubjects, every notification subject) receives
// nothing from it: the lane is the listener's own (listenerOwnStreamLanes), which no consumer
// filter takes. A send on an agent subject, published after the event, is what the consumer
// receives first.
func TestNoConsumerReceivesARefusedMessageEnd(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	subject := RefusedMessageEndSubject("ses_a")
	event := contracts.Envelope{
		EventID:        "evt-refused-message-end",
		Source:         "envoy",
		Topic:          subject,
		DedupeKey:      "envoy.refused_message_end.ses_a.stream-1.7",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "Session ses_a refused a message, which ended done.",
		Payload:        `{"session_id":"ses_a","stream_id":"stream-1","stream_seq":7,"classes":"busy","end":"done"}`,
		TraceID:        "trace-refused-message-end",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.PublishStoredAs(ctx, subject, event, event.DedupeKey); err != nil {
		t.Fatalf("store the event: %v", err)
	}
	if _, err := client.JS().GetLastMsg(Stream, subject); err != nil {
		t.Fatalf("the stream did not store the event on %s: %v", subject, err)
	}
	send := event
	send.EventID, send.Topic, send.DedupeKey, send.Payload = "evt-send", contracts.LegacyAgentSubject("ses_a"), "send.after", ""
	if err := client.PublishStoredAs(ctx, send.Topic, send, send.DedupeKey); err != nil {
		t.Fatalf("store the send: %v", err)
	}

	pull, err := client.JS().PullSubscribe("", "", nats.BindStream(Stream), nats.ConsumerFilterSubjects(StreamSubjects()...), nats.DeliverAll(), nats.AckExplicit())
	if err != nil {
		t.Fatalf("create a consumer on every notification subject: %v", err)
	}
	t.Cleanup(func() { _ = pull.Unsubscribe() })
	messages, err := pull.Fetch(2, nats.MaxWait(2*time.Second))
	if err != nil && !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("fetch: %v", err)
	}
	if len(messages) != 1 || messages[0].Subject != send.Topic {
		subjects := make([]string, len(messages))
		for i, msg := range messages {
			subjects[i] = msg.Subject
		}
		t.Fatalf("the consumer received %q, want the send on %s alone", subjects, send.Topic)
	}
}
