package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	natsgo "github.com/nats-io/nats.go"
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
	var got listenerwire.RoleLaneException
	if err := json.Unmarshal([]byte(exception.Payload), &got); err != nil {
		t.Fatalf("decode exception payload: %v", err)
	}
	want := listenerwire.RoleLaneException{
		OriginalTopic: item.Topic, EventID: item.EventID, Reason: "delivery_failed",
		RecipientSession: sessionID, PayloadSummary: item.PayloadSummary, Payload: item.Payload,
		DedupeKey: item.DedupeKey, Source: item.Source, SourceSession: item.SourceSession,
	}
	if got != want {
		t.Fatalf("delivery exception payload = %+v; want %+v", got, want)
	}
}

type passedDeadlines struct {
	*clocktest.Fake
	bounds []time.Duration
}

func (c *passedDeadlines) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.bounds = append(c.bounds, d)
	return c.Fake.WithTimeout(drainDeadline{Context: ctx, at: time.Now()}, d)
}

func TestAnExceptionTheStreamGaveNoAnswerToIsSentAgainAndStoredOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		untaken, lost       int
		late                time.Duration
		full                bool
		sends, stored, kept int
	}{
		{name: "the first answer is lost", lost: 1, sends: 2, stored: 1},
		{name: "every answer is lost", lost: 3, sends: 3, stored: 1, kept: 1},
		{name: "every answer is lost and the first try ends late", late: bus.PublishBound / 2, lost: 2, sends: 2, stored: 1, kept: 1},
		{name: "no stream takes the first try", untaken: 1, sends: 1, stored: 1},
		{name: "no stream takes any try", untaken: 3, kept: 1},
		{name: "the stream refuses it", full: true, sends: 1, kept: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := listenerTestEnvelope("notifications.team.exception-unanswered", "exception-unanswered-"+id.New())
			item.Payload = strings.Repeat("p", 1<<10)
			lane := bus.ExceptionTopicPrefix + item.Topic
			url := testnats.URL(t)
			relay := testnats.StartUnansweredRelayOn(t, url, lane)
			relay.Misdirect(0, row.untaken, "test.no-stream."+id.New())
			proxy := testnats.StartProxy(t, relay.URL())
			client := setupPublishTestClientOn(t, proxy.URL(), bus.WithStreamMaxBytes(16<<10))
			harness := newListenerDeliveryHarnessOn(t, client)
			watch := setupPublishTestClientOn(t, url, bus.WithStreamMaxBytes(16<<10))
			cfg, clk := harness.config, &passedDeadlines{Fake: clocktest.New(time.Now())}
			cfg.reports = newTestReportKeeper(t, clk)
			heard := subscribeExceptionFrames(t, watch, lane)
			if row.full {
				bustest.FillStream(t, client)
			}
			stream, err := watch.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
			if err != nil {
				t.Fatalf("read the stream's last sequence: %v", err)
			}
			answer := proxy.WithholdPublishAck(bus.Stream, stream.State.LastSeq+1)

			began := clk.Now()
			applied := make(chan struct{})
			go func() {
				defer close(applied)
				applyDeliveryOutcome(cfg, item, deliveryOutcome{sessionID: "ses_exception_unanswered", exceptionReason: "delivery_failed", fanoutRefusal: true})
			}()
			for send := 1; send <= row.sends; send++ {
				testwait.Receive(t, fmt.Sprintf("send %d of the exception", send), heard)
				if send > row.lost {
					answer.Release()
					continue
				}
				bound := bus.PublishBound / 3
				if send == 1 {
					bound += row.late
				}
				clk.Advance(min(bound, began.Add(bus.PublishBound).Sub(clk.Now())))
			}
			testwait.Receive(t, "the delivery outcome to finish applying", applied)
			tries := slices.Clone(clk.bounds[1:])
			if want := row.untaken + row.sends; len(tries) != want {
				t.Errorf("the exception had %d tries, want %d", len(tries), want)
			}
			for _, bound := range tries {
				if bound != bus.PublishBound/3 {
					t.Errorf("a try had %s, want a third of the %s one publish may take", bound, bus.PublishBound)
				}
			}

			lanes, err := watch.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: lane}, natsgo.Context(testwait.Context(t)))
			if err != nil {
				t.Fatalf("read the copies on %s: %v", lane, err)
			}
			if got := lanes.State.Subjects[lane]; got != uint64(row.stored) {
				t.Errorf("the stream stored %d copies of the exception, want %d", got, row.stored)
			}
			if logged := linesIn(harness.logs.String(), reportKeptLine, map[string]any{"event_id": item.EventID}); len(logged) != row.kept {
				t.Errorf("the listener logged %d kept exceptions, want %d:\n%s", len(logged), row.kept, harness.logs.String())
			}
			if row.kept == 1 && !row.full {
				answer.Release()
				again := clk.Now().Add(reportRetry)
				clk.AwaitArmedAt(t, "the next try of the kept exception", again)
				clk.Set(again)
				testwait.Receive(t, "the kept exception's next try", heard)
				awaitNothingUnsent(t, cfg.reports)
				copies, err := watch.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: lane}, natsgo.Context(testwait.Context(t)))
				if err != nil {
					t.Fatalf("read the copies on %s after the kept exception's next try: %v", lane, err)
				}
				if got := copies.State.Subjects[lane]; got != 1 {
					t.Errorf("the stream holds %d copies of the exception after its next try, want 1: each try carries one id", got)
				}
			}
			if later := exceptionFramesThroughMarker(t, watch, heard, item.Topic); len(later) != 0 {
				t.Errorf("the exception reached its subject %d times more than the listener sent it, want none", len(later))
			}
			if lost := linesIn(harness.logs.String(), exceptionPublishFailedLine, nil); len(lost) != 0 {
				t.Errorf("the listener gave up %d exceptions, want none:\n%s", len(lost), harness.logs.String())
			}
		})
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
			payload:       `{"delivery":{"mode":"btw"},"text":"` + logTextWords + `"}`,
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

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAFailedFanoutToALiveSessionEndsAtTheTwentiethDeliveryOfAnOldTerm(t *testing.T) {
	recorded := eventlinetest.Install(t, eventline.Listener, "fanout-last-try", time.Hour)
	const consumer = "listener-fanout-last-try"
	uri := testnats.URL(t)
	acks, sub := watchAcks(t, uri), ackBoundSubscription(t, uri)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessOn(t, client)
	const sessionID, topic = "ses_fanout_last_try", "notifications.github.acme.fanout-last-try.mention"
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
	harness.config.undecided.begin(0, 0, time.Now().Add(-undecidedDelayMax))
	handler := jetStreamDeliveryHandler(harness.config)
	item := listenerTestEnvelope(topic, "fanout-last-try")
	hand := func(delivered uint64) ackRecord {
		msg := ackedDelivery(sub, consumer, 7, delivered)
		msg.Subject, msg.Data = topic, marshalListenerEnvelope(t, item)
		handler(context.Background(), msg)
		return acks.answer(t, consumer, 7, delivered)
	}
	ended := map[string]any{"level": "WARN", "event_id": item.EventID, "delivered": float64(consumerMaxDeliver)}

	if answer := hand(consumerMaxDeliver - 1); !answer.waited(durableRetryDelay) {
		t.Fatalf("the 19th delivery was answered %s, want it sent back for %s", answer, durableRetryDelay)
	}
	if answer := hand(consumerMaxDeliver); !answer.acknowledged() {
		t.Fatalf("the 20th delivery was answered %s, want an acknowledgement", answer)
	}
	durable := bus.ListenerDurable(harness.config.machineID)
	if got := durableOutcomesOf(t, recorded, durable, 7, consumerMaxDeliver-1); !slices.Equal(got, []string{"nak"}) {
		t.Errorf("the lines say the 19th delivery ended as %v, want one nak", got)
	}
	if got := durableOutcomesOf(t, recorded, durable, 7, consumerMaxDeliver); !slices.Equal(got, []string{"give_up"}) {
		t.Errorf("the lines say the 20th delivery ended as %v, want one give_up", got)
	}
	if lines := linesIn(harness.logs.String(), lastTryFailedLine, ended); len(lines) != 1 {
		t.Fatalf("the last try logged %v, want one WARN %q:\n%s", lines, lastTryFailedLine, harness.logs.String())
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

func TestTheFanoutSkipsAMessageStoredBeforeASessionsConsumerStarts(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	run := id.New()
	took := "ses_before_start_took_" + run
	late := "ses_before_start_late_" + run
	topic := "notifications.github.acme.before-start-" + run + ".mention"

	standIn := startSessionStandIn(t, rig.url, took, answerDone)
	rig.subscribe(t, consumerRegistration(took, "epoch-1", topic))
	item, before := rig.storeEvent(t, topic)
	requireFrames(t, standIn.receive(t, 1), item)
	awaitAcked(t, rig.consumers, took, before)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, took)
	rig.deregister(t, took, "")
	rig.awaitNoConsumer(t, took)
	rig.subscribe(t, consumerRegistration(took, "epoch-2", topic))
	rig.subscribe(t, consumerRegistration(late, "epoch-1", topic))
	_, held := rig.storeEvent(t, topic)
	for _, sessionID := range []string{took, late} {
		if entry := rig.entry(t, sessionID); entry.Delivery != session.DeliveryConsumer || entry.ConsumerStart <= before || entry.ConsumerStart > held {
			t.Fatalf("the plant did not take: the entry of %s records delivery %q from %d, want the consumer's from past %d and up to %d",
				sessionID, entry.Delivery, entry.ConsumerStart, before, held)
		}
	}

	durable := "listener-before-start-" + run
	acks := watchAcks(t, rig.url)
	bindTestDurable(t, rig, durable, topic)
	for _, seq := range []uint64{before, held} {
		if answer := acks.answer(t, durable, seq, 1); !answer.acknowledged() {
			t.Fatalf("the first delivery of the message at %d was answered %s, want an acknowledgement", seq, answer)
		}
	}
	for _, sessionID := range []string{took, late} {
		entry := rig.entry(t, sessionID)
		if reason := session.Resolve(item, sessionID, &entry, before, rig.harness.client.DeployedStreamCaptures(topic)); !errors.Is(reason, session.ErrBeforeConsumerStart) {
			t.Fatalf("the message below the consumer start of %s resolves to %v, want %v", sessionID, reason, session.ErrBeforeConsumerStart)
		}
		skip := map[string]any{
			"level": "INFO", "session_id": sessionID, "topic": topic, "event_id": item.EventID, "delivery_status": "skipped",
			"stream_seq": float64(before), "consumer_start": float64(entry.ConsumerStart),
		}
		lines := rig.logLines(t, storedBeforeReaderLine, sessionID)
		if len(lines) != 1 || len(linesIn(rig.harness.logs.String(), storedBeforeReaderLine, skip)) != 1 {
			t.Errorf("the fan-out logged the skips %v for %s, want one, of the message at %d alone, with %v", lines, sessionID, before, skip)
		}
	}
	if logs := rig.harness.logs.String(); strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("a skip logged an ERROR:\n%s", logs)
	}
	if skipped, _ := bodySeriesValue(metricsBody(t, rig.harness), `test_messages_delivered{delivery_status="skipped"}`); skipped != 4 {
		t.Errorf("the two messages count as %v skipped deliveries to the two sessions, want four", skipped)
	}
}

func fanoutToFollowers(t *testing.T, client *bus.Client, url, topic string, entries map[string]session.SessionEntry) (hand func(seq uint64) (contracts.Envelope, ackRecord, string)) {
	t.Helper()
	acks, sub := watchAcks(t, url), ackBoundSubscription(t, url)
	harness := newListenerDeliveryHarnessOn(t, client)
	for sessionID, entry := range entries {
		if _, err := harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
			t.Fatalf("register %s's interest: %v", sessionID, err)
		}
		entry.SelfSubscribed, entry.MachineID = true, "test-machine"
		if err := harness.sessions.Put(sessionID, entry); err != nil {
			t.Fatalf("register %s's entry: %v", sessionID, err)
		}
		testwait.Eventually(t, "the seeded entry of "+sessionID+" to be readable", func() bool {
			_, err := harness.sessions.Get(sessionID)
			return err == nil
		})
	}
	deliver := jetStreamDeliveryHandler(harness.config)
	return func(seq uint64) (contracts.Envelope, ackRecord, string) {
		t.Helper()
		item, consumer := listenerTestEnvelope(topic, "handed-to-followers-"+id.New()), "listener-followers-"+id.New()
		msg := ackedDelivery(sub, consumer, seq, 1)
		msg.Subject, msg.Data = topic, marshalListenerEnvelope(t, item)
		deliver(context.Background(), msg)
		return item, acks.answer(t, consumer, seq, 1), harness.logs.String()
	}
}

func TestASkipForOneSessionLeavesTheMessageToTheOthers(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	const topic, seq, messages = "notifications.github.acme.skip-among-others.mention", 7, 20
	run := id.New()
	skipped, failing := "ses_skipped_"+run, []string{"ses_failing_1_" + run, "ses_failing_2_" + run}
	hand := fanoutToFollowers(t, relayRigClient(t, url), url, topic, map[string]session.SessionEntry{
		skipped:              {Delivery: session.DeliveryConsumer, ConsumerStart: seq + 1},
		"ses_holding_" + run: {Delivery: session.DeliveryConsumer, ConsumerStart: seq},
		failing[0]:           {},
		failing[1]:           {},
	})
	for n := range messages {
		item, answer, logs := hand(seq)
		if !answer.waited(durableRetryDelay) {
			t.Errorf("message %d, skipped for one session and failed for two, was answered %s, want it sent back for %s", n+1, answer, durableRetryDelay)
		}
		for line, want := range map[string][]string{storedBeforeReaderLine: {skipped}, "listener delivery failed": failing} {
			var named []string
			for _, record := range linesIn(logs, line, map[string]any{"event_id": item.EventID}) {
				named = append(named, fmt.Sprint(record["session_id"]))
			}
			slices.Sort(named)
			if !slices.Equal(named, want) {
				t.Errorf("message %d: the lines %q name the sessions %v, want %v", n+1, line, named, want)
			}
		}
	}
}

func TestAMessageBelowTheConsumerStartOnATopicTheStreamDoesNotCaptureStaysAFailedDelivery(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client := relayRigClient(t, url)
	const topic, seq = "notifications.lxspec.below-start.mention", 7
	if client.DeployedStreamCaptures(topic) {
		t.Fatalf("control: the deployed stream captures %s", topic)
	}
	sessionID := "ses_uncaptured_below_start_" + id.New()
	hand := fanoutToFollowers(t, client, url, topic, map[string]session.SessionEntry{
		sessionID: {Delivery: session.DeliveryConsumer, ConsumerStart: seq + 1},
	})
	item, answer, logs := hand(seq)
	if !answer.waited(durableRetryDelay) {
		t.Errorf("the delivery was answered %s, want it sent back for %s", answer, durableRetryDelay)
	}
	lines := linesIn(logs, "listener delivery failed", map[string]any{"level": "ERROR", "session_id": sessionID, "event_id": item.EventID})
	if len(lines) != 1 || !strings.HasPrefix(fmt.Sprint(lines[0]["error"]), session.ErrTopicNotCaptured.Error()) {
		t.Errorf("the failed deliveries logged are %v, want one ERROR giving %q:\n%s", lines, session.ErrTopicNotCaptured, logs)
	}
	if skips := linesIn(logs, storedBeforeReaderLine, nil); len(skips) != 0 {
		t.Errorf("the fan-out logged the skips %v of a message on a topic that no consumer relays, want none", skips)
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

	rig.relays.setOwned(endlessTerm())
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

	rig.relays.setOwned(endlessTerm())
	requireFrames(t, standIn.receive(t, 1), item)
	rig.noneThroughMarker(t, standIn, other)
}
