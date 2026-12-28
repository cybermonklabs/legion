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

func TestTheFanoutReportsItsOwnRefusalsForTheSessionsItDeliversTo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		entry         *session.SessionEntry
		payload       string
		wantException bool
		wantLog       string
		wantAttempt   bool
		core          bool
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
			name:          "a session with no entry is sent a mode that cannot be read",
			payload:       `{"delivery":{"mode":"bogus"}}`,
			wantException: true,
			wantLog:       "listener delivery mode cannot be read unambiguously",
		},
		{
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
			if harness.config.dedupeCache.Seen(bus.MsgIDKey(item), sessionID) {
				t.Fatalf("the fan-out recorded %s as having taken a message it was refused", sessionID)
			}
			if logs := harness.logs.String(); !strings.Contains(logs, tc.wantLog) {
				t.Fatalf("the fan-out never logged %q:\n%s", tc.wantLog, logs)
			}
			if got := harness.config.attemptCache.Seen(bus.MsgIDKey(item), sessionID); got != tc.wantAttempt {
				t.Fatalf("an attempt record of %s is there: %t, want %t", sessionID, got, tc.wantAttempt)
			}
		})
	}
}

func TestTheFanoutRecordsARecipientItCannotReachBeforeItsException(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	sessionID := "ses_fanout_no_path_" + id.New()
	topic := "notifications.github.acme.fanout-no-path-" + id.New() + ".mention"
	if _, err := harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
		t.Fatalf("register %s's interest: %v", sessionID, err)
	}
	if err := harness.sessions.Put(sessionID, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine"}); err != nil {
		t.Fatalf("register %s's entry: %v", sessionID, err)
	}
	testwait.Eventually(t, "the seeded entry of "+sessionID+" to be readable", func() bool {
		_, err := harness.sessions.Get(sessionID)
		return err == nil
	})
	probe := subscribeExceptionFrames(t, harness.client, bus.ExceptionTopicPrefix+">")

	item := listenerTestEnvelope(topic, "fanout-no-path-"+id.New())
	item.Payload = `{"delivery":{"mode":"btw"}}`
	message := marshalListenerEnvelope(t, item)
	harness.coreHandler(&natsgo.Msg{Data: message})
	requireFanoutException(t, exceptionFramesThroughMarker(t, harness.client, probe, topic), item, sessionID)
	if !harness.config.attemptCache.Seen(bus.MsgIDKey(item), sessionID) {
		t.Fatalf("the fan-out published the exception of %s and recorded no attempt for it: every redelivery inside the window raises another", sessionID)
	}

	harness.coreHandler(&natsgo.Msg{Data: message})
	if got := exceptionFramesThroughMarker(t, harness.client, probe, topic); len(got) != 0 {
		t.Fatalf("the exception lane carried %d exceptions after an identical redelivery, want none", len(got))
	}
	if logs := harness.logs.String(); !strings.Contains(logs, "listener attempt-dedupe skip") {
		t.Fatalf("the redelivery of %s was not the attempt-dedupe skip:\n%s", sessionID, logs)
	}
}

func TestTheFanoutReportsARefusalOfASessionOnConsumerDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		payload string
	}{
		{
			name:    "the session does not advertise the mode",
			payload: `{"delivery":{"mode":"btw"}}`,
		},
		{
			name:    "the mode cannot be read",
			payload: `{"delivery":{"mode":"bogus"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			relayed := "ses_consumer_mode_" + id.New()
			topic := "notifications.github.acme.consumer-mode-" + id.New() + ".mention"
			exceptions := subscribeExceptionFrames(t, rig.harness.client, bus.ExceptionTopicPrefix+">")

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
			if rig.harness.config.attemptCache.Seen(bus.MsgIDKey(item), relayed) {
				t.Fatalf("the fan-out recorded an attempt for %s, which it handed the message to nobody for", relayed)
			}
		})
	}
}

func TestTheRelaySendsAFollowedTopicTheDurablePathAlsoReads(t *testing.T) {
	t.Parallel()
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
	if rig.harness.config.attemptCache.Seen(bus.MsgIDKey(item), relayed) || rig.harness.config.dedupeCache.Seen(bus.MsgIDKey(item), relayed) {
		t.Fatalf("the fan-out recorded the message for %s, which it never sent it", relayed)
	}

	rig.relays.setOwned(true)
	requireFrames(t, standIn.receive(t, 1), item)
	rig.noneThroughMarker(t, standIn, relayed)
}

func TestTheFanoutSkipsAMessageOnAFollowedTopicAsAnEchoOfTheSessionThatPublishedIt(t *testing.T) {
	t.Parallel()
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

	for _, sessionID := range []string{sender, other} {
		if rig.harness.config.dedupeCache.Seen(bus.MsgIDKey(item), sessionID) || rig.harness.config.attemptCache.Seen(bus.MsgIDKey(item), sessionID) {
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

	rig.relays.setOwned(true)
	requireFrames(t, standIn.receive(t, 1), item)
	rig.noneThroughMarker(t, standIn, other)
}

func TestTheFanoutRefusesALiveFollowerWhoseFollowedWakeWasNotStored(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, listenerGrant(bus.LegionWakeTopic), []string{"-js"}, false)
	client, err := bus.ConnectOwningStream([]string{asListenerUser(t, uri)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessOn(t, client)
	acks := watchAcks(t, asListenerUser(t, uri))
	run := id.New()
	topic := "notifications.team.unstored-wake-" + run
	live := "ses_fanout_live_" + run
	putWakeFollower(t, harness, "ses_fanout_stopped_"+run, topic, true)
	if _, err := harness.registry.Upsert(store.Interest{SessionID: live, MachineID: harness.config.machineID}, []string{topic}); err != nil {
		t.Fatalf("register %s's interest: %v", live, err)
	}
	if err := harness.sessions.Put(live, session.SessionEntry{SelfSubscribed: true, MachineID: harness.config.machineID}); err != nil {
		t.Fatalf("register %s's entry: %v", live, err)
	}
	testwait.Eventually(t, "the seeded entry of "+live+" to be readable", func() bool {
		_, err := harness.sessions.Get(live)
		return err == nil
	})
	handler := durableTestHandler(t, wireTestRoleForwarder(t, harness.config))
	item := listenerTestEnvelope(topic, "unstored-wake-"+run)
	item.Payload = `{"delivery":{"mode":"btw"}}`
	seen := make(chan *natsgo.MsgMetadata, 2)
	delivery := startEnvelopeDeliveryThrough(t, harness, func(msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			t.Errorf("read the delivery's metadata: %v", err)
			return
		}
		if meta.NumDelivered < 20 {
			if err := msg.Nak(); err != nil {
				t.Errorf("send back delivery %d: %v", meta.NumDelivered, err)
			}
			return
		}
		handler(msg)
		seen <- meta
	}, live, item)
	last := testwait.Receive(t, "the handler to take delivery 20", seen)
	if last.NumDelivered != 20 {
		t.Fatalf("the handler took delivery %d, want delivery 20", last.NumDelivered)
	}
	if got := storedWakeCount(t, client); got != 0 {
		t.Fatalf("the stream holds %d wake reports under the denied grant, want none: the follower's refusal must not rest on a stored wake", got)
	}
	message, err := delivery.exceptions.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read %s's exception on %s's lane: %v", live, topic, err)
	}
	var exception contracts.Envelope
	if err := json.Unmarshal(message.Data, &exception); err != nil {
		t.Fatalf("decode the exception on %s: %v", message.Subject, err)
	}
	requireFanoutException(t, []contracts.Envelope{exception}, item, live)
	if logs := harness.logs.String(); !strings.Contains(logs, "listener subscriber does not advertise delivery mode") {
		t.Fatalf("the fan-out never refused %s:\n%s", live, logs)
	}
	if !harness.config.attemptCache.Seen(bus.MsgIDKey(item), live) {
		t.Fatal("the fan-out published the exception of " + live + " and recorded no attempt for it: every later attempt at the held message raises another")
	}
	answer := acks.answer(t, delivery.consumer, delivery.seq, 20)
	if !answer.waited(listenerConsumerAckWait()) {
		t.Fatalf("the held wake answered %s, want delayed redelivery", answer)
	}
	acks.redeliverNow(t, answer)
	if next := testwait.Receive(t, "the handler to retry the held wake", seen); next.NumDelivered != 21 {
		t.Fatalf("the handler retried delivery %d, want delivery 21", next.NumDelivered)
	}
	if logs := harness.logs.Lines("listener attempt-dedupe skip"); !strings.Contains(logs, live) {
		t.Fatalf("retry did not skip the follower already refused: %s", logs)
	}
	requireNoException(t, delivery)
}
