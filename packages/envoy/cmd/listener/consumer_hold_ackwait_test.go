package main

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestAHoldNAKOutlastsTheDurablesAckWait pins what the consumer-copy hold rests on now that the
// listener's durable acknowledges within 6 s and the hold is 9 s (consumerCopyHold,
// TestUnplaceableRetryWindowFitsTheBoundsItDependsOn): a NAK whose delay is longer than the
// consumer's AckWait has the server redeliver the message at that delay, not at the AckWait. A
// consumer with a 1 s AckWait is NAKed for 3 s, and nothing comes back inside 2 s of the NAK,
// then the message does. Its control is the NAK lost on the wire: a delivery no answer reaches is
// redelivered at the AckWait, inside the same 2 s.
func TestAHoldNAKOutlastsTheDurablesAckWait(t *testing.T) {
	t.Parallel()
	const ackWait, hold = time.Second, 3 * time.Second
	nc := testnats.Connect(t, testnats.URL(t))
	js, err := nc.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream := "HOLD_" + strings.ToUpper(id.New())
	subject := "hold-ackwait." + id.New()
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteStream(stream) })
	if _, err := js.Publish(subject, []byte("copy")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	for _, c := range []struct {
		name string
		// answer settles the first delivery, or leaves it unanswered as a lost NAK does.
		answer func(*natsgo.Msg) error
		// back says whether the message must come back inside 2 s of the answer.
		back bool
	}{
		{"a NAK whose delay outlasts the AckWait", func(m *natsgo.Msg) error { return m.NakWithDelay(hold) }, false},
		{"control: a NAK lost on the wire", func(*natsgo.Msg) error { return nil }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			durable := "hold-" + id.New()
			sub, err := js.PullSubscribe(subject, durable, natsgo.AckExplicit(), natsgo.AckWait(ackWait), natsgo.DeliverAll())
			if err != nil {
				t.Fatalf("create the consumer: %v", err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe(); _ = js.DeleteConsumer(stream, durable) })
			first, err := sub.Fetch(1, natsgo.MaxWait(5*time.Second))
			if err != nil || len(first) != 1 {
				t.Fatalf("fetch the first delivery: %v (%d messages)", err, len(first))
			}
			if err := c.answer(first[0]); err != nil {
				t.Fatalf("answer the first delivery: %v", err)
			}
			if err := nc.Flush(); err != nil {
				t.Fatalf("flush the answer: %v", err)
			}
			answered := time.Now()
			early, err := sub.Fetch(1, natsgo.MaxWait(2*time.Second))
			came := err == nil && len(early) == 1
			if came != c.back {
				t.Fatalf("the message came back %v inside 2 s of the answer (after %s), want %v: the redelivery followed %s",
					came, time.Since(answered).Round(time.Millisecond), c.back, map[bool]string{true: "the AckWait, not the NAK's delay", false: "neither the NAK's delay nor the AckWait"}[came])
			}
			if !came {
				late, err := sub.Fetch(1, natsgo.MaxWait(5*time.Second))
				if err != nil || len(late) != 1 {
					t.Fatalf("the message held %s did not come back: %v", hold, err)
				}
				if took := time.Since(answered); took < hold-200*time.Millisecond {
					t.Fatalf("the message held %s came back after %s", hold, took)
				}
				_ = late[0].Ack()
				return
			}
			_ = early[0].Ack()
		})
	}
}
