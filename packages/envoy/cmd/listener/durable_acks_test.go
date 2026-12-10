package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// countingDurableConfig is the harness's delivery config with its machine durable's answers
// counted on a registry of the test's own (listenerDeliveryHandlerConfig.durableAcks), wired as
// main.go wires it.
func countingDurableConfig(t *testing.T, harness listenerDeliveryHarness) (listenerDeliveryHandlerConfig, *metrics.Registry) {
	t.Helper()
	met := metrics.New()
	cfg := harness.config
	cfg.durableAcks = bus.NewDurableAcks(met)
	return wireTestRoleForwarder(t, cfg), met
}

// listenerAnswers is the listener's count of outcome on met: its machine durable's answers under
// the listener value of envoy_service_durable_acknowledgements_total.
func listenerAnswers(t *testing.T, met *metrics.Registry, outcome string) float64 {
	t.Helper()
	series := fmt.Sprintf("%s{durable=%q,outcome=%q}", bus.DurableAcksMetric, "listener", outcome)
	count, served := listenertest.SampleOf(t, string(met.Text(bus.DurableAcksMetric)), series)
	if !served {
		t.Fatalf("the registry serves no %s", series)
	}
	return count
}

// The machine durable's handler counts each acknowledgement it sends, when it sends it, under
// listener: one of a message no session needs from the durable, sent before the message is decoded
// (jetStreamDeliveryHandler), one of a hand-off the daemon reads, sent unread, and one of a message
// the handler decoded and finished (deliveryMessage.finalize), here an undecodable copy on the agent
// subject of a session nobody has. Each is the handler's +ACK of the message's first delivery, which
// the server takes: the durable holds nothing unacknowledged after them, and the count is exactly
// the acknowledgements the server read, with nothing terminal.
func TestTheListenerCountsEachAcknowledgementOfItsDurableWhenItSendsIt(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg, met := countingDurableConfig(t, harness)
	acks := watchHarnessAcks(t)
	subjects := []string{
		"notifications.team.acks-quiet",
		listenerwire.LegionHandoffSubject("acme", "ses_acks_handed"),
		contracts.LegacyAgentSubject("ses_acks_absent"),
	}
	sequences := make([]uint64, len(subjects))
	for i, subject := range subjects {
		stored, err := harness.client.JS().Publish(subject, []byte("not an envelope"))
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		sequences[i] = stored.Sequence
	}

	// The handler is subscribed before the durable exists: the server pushes what the durable
	// holds the moment it is made, and a push nobody listens for comes back only at the ack wait.
	inbox := natsgo.NewInbox()
	subscription, err := harness.client.Conn.Subscribe(inbox, jetStreamDeliveryHandler(cfg))
	if err != nil {
		t.Fatalf("subscribe the durable's handler on %s: %v", inbox, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := harness.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the durable's subscription: %v", err)
	}
	const consumer = "listener-acks-counted"
	config := natsgo.ConsumerConfig{Durable: consumer, DeliverSubject: inbox}
	applyListenerConsumerPolicy(&config, subjects)
	config.AckWait = time.Hour
	if _, err := harness.client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("make the durable %s: %v", consumer, err)
	}
	t.Cleanup(func() { _ = harness.client.JS().DeleteConsumer(bus.Stream, consumer) })

	for i, seq := range sequences {
		if answer := acks.answer(t, consumer, seq, 1); !answer.acknowledged() {
			t.Fatalf("the handler sent %s for the message on %s, want an acknowledgement", answer, subjects[i])
		}
	}
	awaitDurableState(t, harness.client, consumer, 0, sequences[len(sequences)-1])
	if decoded := strings.Count(harness.logs.String(), "listener decode failed"); decoded != 1 {
		t.Fatalf("the handler decoded %d of the messages, want the agent subject's alone, which it finished itself", decoded)
	}
	acked := testwait.Until(t, "the listener to count the acknowledgements it sent", func() (float64, bool) {
		acked := listenerAnswers(t, met, bus.DurableAcked)
		return acked, acked >= float64(len(subjects))
	})
	if terminal := listenerAnswers(t, met, bus.DurableTerminal); acked != float64(len(subjects)) || terminal != 0 {
		t.Fatalf("the listener counts %v acked and %v terminal, want the %d acknowledgements the server read and none terminal", acked, terminal, len(subjects))
	}
}

// A message the fan-out NAKs at every delivery (a live session whose entry records no way of
// receiving, registerFanoutTarget) counts nothing while the durable's limit allows another
// delivery, and once terminal at the last one: the NAK of that delivery asks for a delivery the
// server makes no more, so the limit ends the message there, and the server holds it no longer
// pending, with nothing acknowledged. (nats-server v2.15.1 moves the durable's acknowledgement
// floor past such a message only at a later acknowledgement, so the floor is not read here.) The
// deliveries before the last two never reach the handler: the test sends each back at once itself,
// and asks for the next delivery of the handler's own two NAKs at once (ackWatch.redeliverNow)
// rather than waiting out their delay.
func TestTheLastDeliveryTheLimitAllowsAnsweredWithANakIsTerminal(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg, met := countingDurableConfig(t, harness)
	const target, topic = "ses_acks_limit", "notifications.team.acks-limit"
	harness.registerFanoutTarget(t, target, topic, nil)
	acks := watchHarnessAcks(t)
	limit := uint64(listenerConsumerMaxDeliver())
	handler := jetStreamDeliveryHandler(cfg)
	run := startEnvelopeDeliveryThrough(t, harness, func(msg *natsgo.Msg) {
		if meta, err := msg.Metadata(); err == nil && meta.NumDelivered < limit-1 {
			if err := msg.Nak(); err != nil {
				t.Errorf("send back delivery %d: %v", meta.NumDelivered, err)
			}
			return
		}
		handler(msg)
	}, target, listenerTestEnvelope(topic, "acks-limit"))

	below := acks.answer(t, run.consumer, run.seq, limit-1)
	if below.answer != string(natsserver.AckNak) {
		t.Fatalf("the handler sent %s, want a NAK: the fan-out to %s failed", below, target)
	}
	if acked, terminal := listenerAnswers(t, met, bus.DurableAcked), listenerAnswers(t, met, bus.DurableTerminal); acked != 0 || terminal != 0 {
		t.Fatalf("after the NAK of delivery %d of %d the listener counts %v acked and %v terminal, want nothing: the server delivers the message again", limit-1, limit, acked, terminal)
	}
	acks.redeliverNow(t, below)
	last := acks.answer(t, run.consumer, run.seq, limit)
	if last.answer != string(natsserver.AckNak) {
		t.Fatalf("the handler sent %s, want a NAK of the last delivery", last)
	}
	terminal := testwait.Until(t, "the listener to count the message the limit ended", func() (float64, bool) {
		terminal := listenerAnswers(t, met, bus.DurableTerminal)
		return terminal, terminal >= 1
	})
	if acked := listenerAnswers(t, met, bus.DurableAcked); terminal != 1 || acked != 0 {
		t.Fatalf("the listener counts %v terminal and %v acked, want the one message the limit ended as terminal and nothing acked", terminal, acked)
	}
	acks.redeliverNow(t, last)
	awaitDurableState(t, harness.client, run.consumer, 0, 0)
}
