package main

import (
	"encoding/json"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func subscribeExceptionFrames(t *testing.T, client *bus.Client, subject string) <-chan *natsgo.Msg {
	t.Helper()
	received := make(chan *natsgo.Msg, 32)
	sub, err := client.Conn.ChanSubscribe(subject, received)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the exception subscription to %s: %v", subject, err)
	}
	return received
}

// exceptionFramesThroughMarker reads the exception subscription through a later publish
// on the same connection. Call it after the handler returns or the durable has acknowledged.
func exceptionFramesThroughMarker(t *testing.T, client *bus.Client, received <-chan *natsgo.Msg, topic string) []contracts.Envelope {
	t.Helper()
	subject := bus.ExceptionTopicPrefix + topic
	marker := "test exception marker " + id.New()
	if err := client.Conn.Publish(subject, []byte(marker)); err != nil {
		t.Fatalf("publish the marker on %s: %v", subject, err)
	}
	var exceptions []contracts.Envelope
	for {
		msg := testwait.Receive(t, "the next exception frame through the marker on "+subject, received)
		if msg.Subject == subject && string(msg.Data) == marker {
			return exceptions
		}
		var exception contracts.Envelope
		if err := json.Unmarshal(msg.Data, &exception); err != nil {
			t.Fatalf("decode the exception on %s: %v", msg.Subject, err)
		}
		exceptions = append(exceptions, exception)
	}
}

func requireFanoutException(t *testing.T, exceptions []contracts.Envelope, item contracts.Envelope, sessionID string) {
	t.Helper()
	if len(exceptions) != 1 {
		t.Fatalf("the exception lane carried %d exceptions, want one delivery_failed for %s", len(exceptions), sessionID)
	}
	exception := exceptions[0]
	if err := exception.Validate(); err != nil {
		t.Fatalf("exception envelope validation: %v", err)
	}
	if exception.Source != "envoy" || exception.SourceEventID != item.EventID || exception.Topic != bus.ExceptionTopicPrefix+item.Topic {
		t.Fatalf("exception source, source event and topic = %q, %q, %q; want %q, %q, %q",
			exception.Source, exception.SourceEventID, exception.Topic, "envoy", item.EventID, bus.ExceptionTopicPrefix+item.Topic)
	}
	var got deliveryExceptionPayload
	if err := json.Unmarshal([]byte(exception.Payload), &got); err != nil {
		t.Fatalf("decode exception payload: %v", err)
	}
	want := deliveryExceptionPayload{
		OriginalTopic: item.Topic, EventID: item.EventID, Reason: "delivery_failed",
		RecipientSession: sessionID, PayloadSummary: item.PayloadSummary, Payload: item.Payload,
		DedupeKey: item.DedupeKey, Source: item.Source, SourceSession: item.SourceSession,
	}
	if got != want {
		t.Fatalf("delivery exception payload = %+v; want %+v", got, want)
	}
}

// The fan-out reports its own refusal of a message on a followed topic for every recipient it
// delivers to: a session on the core path and one whose entry is gone. Each refusal records its
// recipient before publishing its exception, so an identical redelivery inside the attempt window
// is a dedupe skip rather than a second exception
// (TestListenerDeliveryHandler_FanoutRefusalDedupesAfterExceptionDelivery).
//
// Neither recipient is on consumer delivery, so this test pins what the fan-out does where no
// consumer holds the message. The recipient whose own consumer does is pinned by
// TestTheFanoutReportsARefusalOfASessionOnConsumerDelivery below.
//
// A session with no entry leaves no attempt record whichever refusal it meets (INFRA-594): a
// mode it does not advertise cannot be judged against an entry there is none of, so the message
// is taken and the resolution that then fails records nothing, and a mode that cannot be read is
// refused before the entry is read at all but recorded only where the resolution succeeded.
func TestTheFanoutReportsItsOwnRefusalsForTheSessionsItDeliversTo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// entry is the recipient's session entry, nil for a recipient that has none.
		entry   *session.SessionEntry
		payload string
		// wantException is whether the fan-out publishes a delivery_failed exception naming the
		// recipient, and wantLog the line it writes for it.
		wantException bool
		wantLog       string
		// wantAttempt is whether an attempt record of the recipient is left behind, which is what
		// makes a redelivery inside the window a dedupe skip rather than a second exception.
		wantAttempt bool
		// core hands the message to the core lane rather than to the durable, so both lanes are
		// driven here. The verdict is the same either way, because judgeFollowedTopic is never
		// told the lane: its signature takes no deliveryMessage, so a core message earns the
		// verdict a durable one would. The durable path does read a stored message for each of
		// these recipients, an entry no consumer of its own backs and an entry there is none of
		// alike (durableNeedsDelivery): a message only the consumers of the sessions following
		// its topic hold is the one it acknowledges unread.
		core bool
	}{
		{
			name:          "a self-subscribed session on the core path does not advertise the mode",
			entry:         &session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine"},
			payload:       `{"delivery":{"mode":"btw"}}`,
			wantException: true,
			wantLog:       "listener subscriber does not advertise delivery mode",
			wantAttempt:   true,
			core:          true,
		},
		{
			name:          "a self-subscribed session on the core path is sent a mode that cannot be read",
			entry:         &session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Capabilities: []string{"btw"}},
			payload:       `{"delivery":{"mode":"bogus"}}`,
			wantException: true,
			wantLog:       "listener delivery mode cannot be read unambiguously",
			wantAttempt:   true,
			core:          true,
		},
		{
			// Refused, since judgeFollowedTopic reads a mode nobody can advertise before it looks
			// for an entry, but recorded nowhere: the resolution of this recipient fails
			// (session.ErrNoSessionRecord), and an attempt record names a delivery that was never
			// made.
			name:          "a session with no entry is sent a mode that cannot be read",
			payload:       `{"delivery":{"mode":"bogus"}}`,
			wantException: true,
			wantLog:       "listener delivery mode cannot be read unambiguously",
		},
		{
			// No entry is no refusal: a mode nobody advertises cannot be judged against an entry
			// there is none of (judgeFollowedTopic), so the message is taken and the resolution
			// fails instead, which records nothing.
			name:    "a session with no entry cannot be judged against a mode it does not advertise",
			payload: `{"delivery":{"mode":"btw"}}`,
			wantLog: "listener delivery failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			harness := newListenerDeliveryHarness(t)
			sessionID := "ses_fanout_refusal_" + id.New()
			topic := "notifications.github.acme.fanout-refusal-" + id.New() + ".mention"
			if _, err := harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
				t.Fatalf("register %s's interest: %v", sessionID, err)
			}
			if tc.entry != nil {
				if err := harness.sessions.Put(sessionID, *tc.entry); err != nil {
					t.Fatalf("register %s's entry: %v", sessionID, err)
				}
				// A write reaches the cache the fan-out reads through the handle's epoch
				// (session.SessionRegistry.PutWithin, kvwatch.Copy.Put), which drops it where
				// the watcher's own warm-up has moved that epoch since; the row then arrives
				// with the watcher's delivery of it instead, a moment later. Every row below
				// turns on the entry this path read -- an attempt record is left only for a
				// session whose entry it read and nothing reaches (fanoutDelivery) -- so the
				// message goes to the handler once that read answers, never on the write alone.
				testwait.Eventually(t, "the seeded entry of "+sessionID+" to be readable", func() bool {
					_, err := harness.sessions.Get(sessionID)
					return err == nil
				})
			}
			probe := subscribeExceptionFrames(t, harness.client, bus.ExceptionTopicPrefix+">")

			handler := harness.handler
			if tc.core {
				handler = harness.coreHandler
			}
			item := listenerTestEnvelope(topic, "fanout-refusal-"+id.New())
			item.Payload = tc.payload
			handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
			exceptions := exceptionFramesThroughMarker(t, harness.client, probe, topic)
			if tc.wantException {
				requireFanoutException(t, exceptions, item, sessionID)
			} else if len(exceptions) != 0 {
				t.Fatalf("the exception lane carried %d exceptions, want none", len(exceptions))
			}
			if logs := harness.logs.String(); !strings.Contains(logs, tc.wantLog) {
				t.Fatalf("the fan-out never logged %q:\n%s", tc.wantLog, logs)
			}
			if got := ledgerAttempted(t, harness.config, item.DedupeKey, sessionID); got != tc.wantAttempt {
				t.Fatalf("an attempt of %s stands in the delivery ledger: %t, want %t", sessionID, got, tc.wantAttempt)
			}
		})
	}
}

// A recipient the fan-out read an entry for and nothing reaches -- an entry with no consumer of
// its own holding the message (session.ErrNoSessionRecord), the record a build before
// dispatch://INFRA-771 left for a session on the core path -- has its attempt recorded before
// the exception of its refusal is published, so a redelivery of the identical message inside the
// attempt window is the attempt-dedupe skip ledgerAttempt makes of it and raises no second
// exception. This path is that recipient's one report (fanoutDelivery), so without the record
// each stored copy of one event, and each redelivery of every copy, would raise an exception of
// its own.
//
// The two recipients beside it record nothing and give that dedupe up, each for its own reason:
// a session whose entry is gone was never read, so a record would name a delivery that could not
// have been made (the rows above with no entry), and a session whose own consumer holds the
// message is delivered by that consumer's relay, which a record would make hold its copy, the
// session's later messages behind it.
func TestTheFanoutRecordsARecipientItCannotReachBeforeItsException(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	sessionID := "ses_fanout_no_path_" + id.New()
	topic := "notifications.github.acme.fanout-no-path-" + id.New() + ".mention"
	if _, err := harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
		t.Fatalf("register %s's interest: %v", sessionID, err)
	}
	// The entry of a session on no delivery path at all: no consumer of its own holding its
	// messages, so the fan-out's one resolution of it is session.ErrNoSessionRecord.
	if err := harness.sessions.Put(sessionID, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine"}); err != nil {
		t.Fatalf("register %s's entry: %v", sessionID, err)
	}
	// The attempt record this test is about is left only for a session whose entry the fan-out
	// read, so the message goes to the handler once that read answers rather than on the write
	// alone (the wait above the table).
	testwait.Eventually(t, "the seeded entry of "+sessionID+" to be readable", func() bool {
		_, err := harness.sessions.Get(sessionID)
		return err == nil
	})
	probe := subscribeExceptionFrames(t, harness.client, bus.ExceptionTopicPrefix+">")

	// The refusal: a delivery mode this entry does not advertise. The core lane carries it, as it
	// carries every message such a session is fanned out, the durable path acknowledging a stored
	// one unread (durableNeedsDelivery).
	item := listenerTestEnvelope(topic, "fanout-no-path-"+id.New())
	item.Payload = `{"delivery":{"mode":"btw"}}`
	message := marshalListenerEnvelope(t, item)
	harness.coreHandler(&natsgo.Msg{Data: message})
	requireFanoutException(t, exceptionFramesThroughMarker(t, harness.client, probe, topic), item, sessionID)
	// The refusal's attempt stands in the ledger, kept beside its exception (fanoutRefusalOutcome).
	if !ledgerAttempted(t, harness.config, item.DedupeKey, sessionID) {
		t.Fatalf("the fan-out published the exception of %s and recorded no attempt for it: every redelivery inside the window raises another", sessionID)
	}

	// The identical message again, as a redelivery of the same stored copy reaches this listener.
	harness.coreHandler(&natsgo.Msg{Data: message})
	if got := exceptionFramesThroughMarker(t, harness.client, probe, topic); len(got) != 0 {
		t.Fatalf("the exception lane carried %d exceptions after an identical redelivery, want none", len(got))
	}
	if logs := harness.logs.String(); !strings.Contains(logs, "listener attempt-dedupe skip") {
		t.Fatalf("the redelivery of %s was not the attempt-dedupe skip:\n%s", sessionID, logs)
	}
}

// A message on a followed topic that a session on consumer delivery cannot be given -- its
// targeted delivery mode is one the session does not advertise, or one no session can be shown to
// advertise because it cannot be read unambiguously -- is reported by the durable path's fan-out,
// with one delivery_failed exception for that session.
//
// A session's relay publishes every frame unjudged (sessionRelays.relayNATS) and the plugin drops
// a frame whose delivery mode it cannot read without a word, so a refusal left to that relay
// would be reported by nobody. The fan-out takes no ledger attempt for it: it hands the message
// to nobody, so a record would have the relay's own copy of the next event under that key
// skipped as one already on its way.
func TestTheFanoutReportsARefusalOfASessionOnConsumerDelivery(t *testing.T) {
	// Not parallel: its read of the delivery ledger (ledgerAttempted) is two JetStream requests, each
	// under the handle's 2 s wait (listenerStateRequestWait), which the -race run of the whole
	// package outlasted beside its other rows.
	for _, tc := range []struct {
		name string
		// payload is what the publisher sends.
		payload string
	}{
		{
			name:    "the session does not advertise the mode",
			payload: `{"delivery":{"mode":"btw"}}`,
		},
		{
			// Any publisher can send this: the publish route reads the mode only for sends and
			// role forwards.
			name:    "the mode cannot be read",
			payload: `{"delivery":{"mode":"bogus"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Unowned, so no relay runs: the fan-out is the only path that reads the message, and
			// the test orders them by construction rather than by timing.
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			relayed := "ses_consumer_mode_" + id.New()
			topic := "notifications.github.acme.consumer-mode-" + id.New() + ".mention"
			exceptions := subscribeExceptionFrames(t, rig.harness.client, bus.ExceptionTopicPrefix+">")

			// The session under test: on consumer delivery, following the topic, and advertising
			// no delivery mode at all.
			rig.subscribe(t, consumerRegistration(relayed, "epoch-1", topic))
			if entry := rig.entry(t, relayed); entry.Delivery != session.DeliveryConsumer {
				t.Fatalf("the session's entry records delivery %q, want the consumer's", entry.Delivery)
			}
			keepTheDurableReading(t, rig, topic)
			durable := "listener-consumer-mode-" + id.New()
			bindTestDurable(t, rig, durable, topic)

			item := listenerTestEnvelope(topic, "consumer-mode-"+id.New())
			item.Payload = tc.payload
			ack, err := rig.harness.client.JS().Publish(topic, marshalListenerEnvelope(t, item))
			if err != nil {
				t.Fatalf("store the message: %v", err)
			}
			awaitFanoutFinished(t, rig, durable, ack.Sequence)

			if reasons := deliveryExceptionsFor(t, rig.harness.client, exceptions, topic, relayed); len(reasons) != 1 || reasons[0] != "delivery_failed" {
				t.Fatalf("the exception lanes carried %v for the session on consumer delivery, want one delivery_failed: its relay judges nothing, so the fan-out reports the refusal", reasons)
			}
			if ledgerAttempted(t, rig.harness.config, item.DedupeKey, relayed) {
				t.Fatalf("the fan-out left an attempt for %s in the delivery ledger, which it handed the message to nobody for", relayed)
			}
		})
	}
}

// A message on a followed topic a session on consumer delivery takes reaches it as a relay frame
// when another interest on that topic sends the same message down the durable path: the session's
// consumer holds it and its relay is what sends it, so the fan-out hands it to nobody and records
// neither an attempt nor a dedupe key for it -- records that would have the next copy of the same
// event skipped as one the session already has (INFRA-594).
func TestTheRelaySendsAFollowedTopicTheDurablePathAlsoReads(t *testing.T) {
	t.Parallel()
	// Unowned, so no relay runs until the fan-out has read the message: the test orders the two
	// paths by construction rather than by timing.
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	relayed := "ses_consumer_take_" + id.New()
	topic := "notifications.github.acme.consumer-take-" + id.New() + ".mention"

	standIn := startSessionStandIn(t, rig.url, relayed, answerDone)
	rig.subscribe(t, consumerRegistration(relayed, "epoch-1", topic))
	if entry := rig.entry(t, relayed); entry.Delivery != session.DeliveryConsumer {
		t.Fatalf("the session's entry records delivery %q, want the consumer's", entry.Delivery)
	}
	keepTheDurableReading(t, rig, topic)
	durable := "listener-consumer-take-" + id.New()
	bindTestDurable(t, rig, durable, topic)

	item := listenerTestEnvelope(topic, "consumer-take-"+id.New())
	ack, err := rig.harness.client.JS().Publish(topic, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store the message: %v", err)
	}
	awaitFanoutFinished(t, rig, durable, ack.Sequence)
	if ledgerAttempted(t, rig.harness.config, item.DedupeKey, relayed) || ledgerDelivered(t, rig.harness.config, item.DedupeKey, relayed) {
		t.Fatalf("the fan-out recorded the message for %s, which it never sent it", relayed)
	}

	rig.relays.setOwned(endlessTerm())
	requireFrames(t, standIn.receive(t, 1), item)
	rig.noneThroughMarker(t, standIn, relayed)
}

// A message on a topic the session that published it follows is skipped for that session as an
// echo: the fan-out hands it back to nobody, reports no failure of it, and writes no ledger
// record for it, so the next event under that key still reaches it. Every other session
// following the topic is given the message as usual, by the relay of its own consumer, which
// the fan-out records nothing for either.
//
// Both sessions are on consumer delivery, the shape every live registration has, and the message
// is stored, so the durable path's fan-out is the lane that reads it: the listener's core
// handler is wired to the role lane alone (bus.ConnectRoleLane on notifications.role.>). The
// third interest is what keeps that path reading the topic at all (keepTheDurableReading): with
// only the two consumers' interests the durable would acknowledge the message before it decoded
// it (durableNeedsDelivery), and the fan-out would never judge it.
func TestTheFanoutSkipsAMessageOnAFollowedTopicAsAnEchoOfTheSessionThatPublishedIt(t *testing.T) {
	t.Parallel()
	// Unowned, so no relay runs until the fan-out has read the message: the test orders the two
	// paths by construction rather than by timing.
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	run := id.New()
	sender := "ses_echo_sender_" + run
	other := "ses_echo_other_" + run
	topic := "notifications.team.echo-" + run
	standIn := startSessionStandIn(t, rig.url, other, answerDone)
	exceptions := subscribeExceptionFrames(t, rig.harness.client, bus.ExceptionTopicPrefix+">")
	for _, sessionID := range []string{sender, other} {
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
		if entry := rig.entry(t, sessionID); entry.Delivery != session.DeliveryConsumer {
			t.Fatalf("the entry of %s records delivery %q, want the consumer's", sessionID, entry.Delivery)
		}
	}
	keepTheDurableReading(t, rig, topic)
	durable := "listener-echo-" + id.New()
	bindTestDurable(t, rig, durable, topic)

	item := listenerTestEnvelope(topic, "echo-"+run)
	item.SourceSession = sender
	ack, err := rig.harness.client.JS().Publish(topic, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store the message: %v", err)
	}
	awaitFanoutFinished(t, rig, durable, ack.Sequence)

	// Neither session has a ledger record: the echo is disposed of before the ledger is asked, and
	// the other session's own consumer relays the message, which the fan-out asks the ledger
	// nothing for (fanoutDelivery).
	for _, sessionID := range []string{sender, other} {
		if ledgerDelivered(t, rig.harness.config, item.DedupeKey, sessionID) || ledgerAttempted(t, rig.harness.config, item.DedupeKey, sessionID) {
			t.Fatalf("the fan-out recorded %s, which it handed the message to nobody for", sessionID)
		}
	}
	if reasons := deliveryExceptionsFor(t, rig.harness.client, exceptions, topic, sender); len(reasons) != 0 {
		t.Fatalf("the exception lanes carried %v for %s, want none: the message it published itself is skipped, not failed", reasons, sender)
	}
	var echoes []string
	for _, line := range strings.Split(rig.harness.logs.String(), "\n") {
		if strings.Contains(line, "listener skip echo") {
			echoes = append(echoes, line)
		}
	}
	if len(echoes) != 1 || !strings.Contains(echoes[0], sender) {
		t.Fatalf("the fan-out logged %d echoes, want one naming %s:\n%s", len(echoes), sender, rig.harness.logs.String())
	}

	// The message the fan-out handed to nobody is still the other session's to receive: the
	// relay of its own consumer is what sends it.
	rig.relays.setOwned(endlessTerm())
	requireFrames(t, standIn.receive(t, 1), item)
	rig.noneThroughMarker(t, standIn, other)
}
