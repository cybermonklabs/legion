package bus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A GitHub delivery published twice under its GUID, as the webhook listener publishes a redelivery
// GitHub sent under the delivery's own GUID, is stored once: every reader of the stream, a
// JetStream consumer, gets one copy. A core NATS subscriber of the subject gets both, since the
// MsgId decides what the stream stores and not what the subject carries (contracts/dedupe.go).
// This is the control for the census of who acts on a repeated delivery: it tells a core
// subscriber from a stream reader by what each receives, so a census that finds no core
// subscriber of notifications.github.> among the programs that act finds the only kind of reader
// a repeat inside the stream's duplicate window reaches. A second GUID reaches both, so "one copy"
// is not simply what the JetStream reader always gets.
func TestARepeatedGitHubDeliveryReachesACoreSubscriberTwiceAndTheStreamsReadersOnce(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	topic := contracts.GithubSubject("acme", "widgets", "pr.7.comment")

	core := testnats.Connect(t, uri)
	coreSub, err := core.SubscribeSync("notifications.github.>")
	if err != nil {
		t.Fatalf("core subscribe: %v", err)
	}
	if err := core.Flush(); err != nil {
		t.Fatalf("flush the core subscription: %v", err)
	}
	streamSub, err := client.JS().SubscribeSync(topic, nats.BindStream(Stream), nats.DeliverNew(), nats.AckNone())
	if err != nil {
		t.Fatalf("stream subscribe: %v", err)
	}
	t.Cleanup(func() { _ = streamSub.Unsubscribe() })

	delivery := func(guid, eventID string) contracts.Envelope {
		return contracts.Envelope{
			EventID:        eventID,
			Source:         "github",
			SourceEventID:  guid,
			Topic:          topic,
			DedupeKey:      "github." + guid,
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: "a pull request comment",
			TraceID:        "trace-" + eventID,
		}
	}
	const first, second = "6f1c8a3e-0d2b-4c1a-9e5f-111111111111", "6f1c8a3e-0d2b-4c1a-9e5f-222222222222"
	for i, item := range []contracts.Envelope{delivery(first, "e1"), delivery(first, "e2"), delivery(second, "e3")} {
		duplicate, err := client.PublishReportingDuplicate(item)
		if err != nil {
			t.Fatalf("publish %d: %v", i+1, err)
		}
		if want := i == 1; duplicate != want {
			t.Fatalf("publish %d (%s) reported duplicate %t, want %t", i+1, item.SourceEventID, duplicate, want)
		}
	}

	count := func(sub *nats.Subscription) int {
		n := 0
		for {
			if _, err := sub.NextMsg(2 * time.Second); err != nil {
				return n
			}
			n++
		}
	}
	if got := count(coreSub); got != 3 {
		t.Fatalf("the core subscriber got %d messages, want 3: both copies of the first delivery and the second", got)
	}
	if got := count(streamSub); got != 2 {
		t.Fatalf("the stream's reader got %d messages, want 2: one copy of each delivery", got)
	}
}
