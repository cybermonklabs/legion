package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolenotice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	natsgo "github.com/nats-io/nats.go"
)

// The listener's dead letter to a sender of the longest session id it delivers to
// (native.LegacySessionIDMaxBytes) is stored on the sender's whole agent subject, with that subject
// as its topic, and the listener's durable decides it as a message to that session
// (agentSubjectDelivery), which records its attempt. A topic other than the subject the letter is
// stored on, such as a cut sender, makes it a stored forward (storedForwardDelivery), which records
// none.
func TestTheDeadLetterOfALongSenderGoesToItsWholeSubject(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	sender := strings.Repeat("s", native.LegacySessionIDMaxBytes)
	subject := contracts.LegacyAgentSubject(sender)
	const role = "INFRA-12/tester"
	copied := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "publish.long-sender")
	copied.SourceSession = sender
	kept := time.Now().Add(-2 * time.Hour)
	stored := bus.StoredMessage{Sequence: 9, Time: kept, MsgID: bus.KeptMsgID(copied.DedupeKey, role)}
	letter, msgID := keptRoleDeadLetter(role, stored, copied, kept.Add(time.Hour+time.Minute), rolenotice.Drop{Reason: rolenotice.Expired})
	if letter.Topic != subject {
		t.Fatalf("the letter's topic is %q, want the sender's whole agent subject %q", letter.Topic, subject)
	}

	consumer := "listener-long-sender-" + id.New()
	subscription, err := startListenerSubscription(t.Context(), harness.client, consumer, harness.handler, nil)
	if err != nil {
		t.Fatalf("start the durable: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := harness.config.publishDeadLetter(t.Context(), letter.Topic, letter, msgID); err != nil {
		t.Fatalf("store the dead letter: %v", err)
	}
	storedLetter, err := harness.client.JS().GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("read the stored letter on %s: %v", subject, err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(storedLetter.Data, &item); err != nil || item.EventID != letter.EventID || item.Topic != subject {
		t.Fatalf("the message stored on %s is %+v (%v), want the letter with that topic", subject, item, err)
	}

	ctx := testwait.Context(t)
	testwait.Until(t, "the durable to acknowledge the letter", func() (*natsgo.ConsumerInfo, bool) {
		info, err := harness.client.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("read the durable: %v", err)
		}
		return info, info.Delivered.Stream >= storedLetter.Sequence && info.AckFloor.Stream >= info.Delivered.Stream && info.NumAckPending == 0
	})
	if !harness.config.attemptCache.Seen(bus.MsgIDKey(letter), sender) {
		t.Fatalf("the durable recorded no attempt to %s, so it decided the letter as a stored forward, not as a message to that session:\n%s", sender, harness.logs.String())
	}
}
