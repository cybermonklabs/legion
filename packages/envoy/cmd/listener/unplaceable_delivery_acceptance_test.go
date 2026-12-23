package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	deliveredCounter = "test_messages_delivered"
	nakedCounter     = "test_messages_naked"
)

type deliveryRecord struct {
	Level          string `json:"level"`
	Msg            string `json:"msg"`
	SessionID      string `json:"session_id"`
	Topic          string `json:"topic"`
	EventID        string `json:"event_id"`
	DeliveryStatus string `json:"delivery_status"`
	Error          string `json:"error"`
}

func deliveryRecords(t *testing.T, logs, message string) []deliveryRecord {
	t.Helper()
	var found []deliveryRecord
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var record deliveryRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q is not JSON: %v", line, err)
		}
		if record.Msg == message {
			found = append(found, record)
		}
	}
	return found
}

func metricsBody(t *testing.T, harness listenerDeliveryHarness) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	harness.metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("/metrics: status %d, body %s", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

func counterValue(t *testing.T, body, series string) int64 {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		name, value, found := strings.Cut(line, " ")
		if !found || name != series {
			continue
		}
		var count int64
		if _, err := fmt.Sscanf(value, "%d", &count); err != nil {
			t.Fatalf("metrics line %q does not carry a count: %v", line, err)
		}
		return count
	}
	return -1
}

func deliveredSeries(status string) string {
	return fmt.Sprintf(`%s{delivery_status=%q}`, deliveredCounter, status)
}

func agentWakeProbe(t *testing.T, harness listenerDeliveryHarness) *natsgo.Subscription {
	t.Helper()
	wakes, err := harness.client.Conn.SubscribeSync(bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", bus.LegionWakeTopic, err)
	}
	t.Cleanup(func() { _ = wakes.Unsubscribe() })
	if err := harness.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the wake subscription: %v", err)
	}
	return wakes
}

// A delivery to an agent subject reads its target from the session bucket itself when this
// listener's cache has not seen it, exactly as the send route does
// (TestSendReadsTheSessionStoreWhileTheCacheIsCold, send_route_acceptance_test.go): the cache
// follows the bucket through a watcher and so trails it, and a delivery that takes the cache's miss
// for an answer reports the wake of a session that is registered, whose own consumer holds the
// message all along. This drives the listener's own delivery handler with a session another
// listener registered a moment ago, through a listener whose cache was warm before that write and
// has followed nothing since, which is the same miss a cache still refilling after a reconnect has.
// The harness sets no agent wait, so a delivery that took the miss for an answer would report the
// wake at once. The handler reads the bucket on a clock held to the give-up (heldToTheGiveUp), so
// its read answers however long the bucket takes: a read its bound cut off would leave this
// delivery, which has no next delivery to decide it, to be decided as one with no record
// (unreadAgentDelivery), and its wake reported.
//
// The negative control is the Get below: if the cache held the target the delivery would prove
// nothing about reading through to the bucket, since every warm-cache delivery acknowledges it.
func TestAgentDeliveryReadsTheSessionStoreWhileTheCacheIsCold(t *testing.T) {
	t.Parallel()
	const target = "ses_cold_cache_delivery_target"
	harness := unplaceableHarness(t)

	if err := harness.sessions.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("warm the delivering listener's session cache: %v", err)
	}
	harness.sessions.StopWatch()
	registrar, err := session.OpenSessionRegistry(t.Context(), harness.client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the registering listener's session registry: %v", err)
	}
	if err := registrar.Put(target, session.SessionEntry{
		SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/" + target, Title: "cold target",
		Delivery: session.DeliveryConsumer, Epoch: "e",
	}); err != nil {
		t.Fatalf("register %s through the other listener: %v", target, err)
	}

	if entry, err := harness.sessions.Get(target); err == nil {
		t.Fatalf("the delivering listener's cache already holds %s (%+v): the delivery below would prove nothing about reading through to the bucket", target, entry)
	} else if !strings.Contains(err.Error(), natsgo.ErrKeyNotFound.Error()) {
		t.Fatalf("the delivering listener's cache answers %v for %s, want %v", err, target, natsgo.ErrKeyNotFound)
	}

	wakes := agentWakeProbe(t, harness)
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "cold-cache-agent-delivery")
	data := marshalListenerEnvelope(t, item)
	testwait.Returns(t, "the delivery to read "+target+"'s record from the bucket and settle", func() {
		harness.handler(&natsgo.Msg{Data: data})
	})

	body := metricsBody(t, harness)
	if got := counterValue(t, body, deliveredSeries("skipped")); got != 1 {
		t.Fatalf("%s = %d, want 1 - a delivery that read through to the bucket finds the session's record:\n%s", deliveredSeries("skipped"), got, body)
	}
	if got := counterValue(t, body, deliveredSeries("wake_reported")); got != -1 {
		t.Fatalf("%s = %d, want no series at all - the bucket holds the target's record:\n%s", deliveredSeries("wake_reported"), got, body)
	}
	if reports := deliveryRecords(t, harness.logs.String(), "listener agent wake reported"); len(reports) != 0 {
		t.Fatalf("%d wake lines, want none: the bucket holds the target's record:\n%s", len(reports), harness.logs.String())
	}
	requireNoWake(t, newWakeReporter(t.Context(), harness.client), wakes, wakeKindAgent, target)
}

// A delivery whose read of its target's session record did not answer within its bound
// (deliverySessionReadTimeout) is logged at WARN at that delivery (agentSubjectDelivery), naming
// the session, the event, the bound and the read's error, beside the line unreadAgentDelivery
// logs once for the message. A read that answered writes no line: a target the cache holds is
// read from the cache, here while every bucket read fails, and a target the bucket holds no record
// of is gone.
func TestAnAgentDeliveryLogsAtWarnASessionReadThatDidNotAnswer(t *testing.T) {
	t.Parallel()
	const (
		unreadLine = "listener agent delivery could not read the session's record within its bound"
		cached     = "ses_delivery_warn_cached"
		gone       = "ses_delivery_warn_gone"
		unread     = "ses_delivery_warn_unread"
	)
	harness := unplaceableHarness(t)
	if err := harness.sessions.Put(cached, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/" + cached}); err != nil {
		t.Fatalf("register %s: %v", cached, err)
	}
	if _, state := harness.sessions.Lookup(cached); !notGone(state) {
		t.Fatalf("the session cache answers %s as %v: its delivery would read the bucket", cached, state)
	}
	harness.sessions.StopWatch()
	for _, target := range []string{gone, unread} {
		if _, err := harness.sessions.Get(target); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("the session cache answers %s with %v, want %v: its delivery would read no bucket", target, err, natsgo.ErrKeyNotFound)
		}
	}
	deliver := func(t *testing.T, target string) contracts.Envelope {
		t.Helper()
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), target+"-warn")
		harness.handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
		return item
	}
	unreadLines := func(target string) []map[string]any {
		return linesIn(harness.logs.String(), unreadLine, map[string]any{"session_id": target})
	}

	// Not parallel: the subtests are steps on the one harness, in order: the first reads the
	t.Run("control: the bucket holds no record of the target", func(t *testing.T) {
		deliver(t, gone)
		if lines := unreadLines(gone); len(lines) != 0 {
			t.Fatalf("the delivery to %s logged %v, want no line: the bucket answered that it holds no record", gone, lines)
		}
	})

	failure := errors.New("the session bucket's read did not answer")
	swapSessionBucket(t, nil, harness.sessions, func(kv natsgo.KeyValue) natsgo.KeyValue {
		return bucketThatFails{KeyValue: kv, err: failure}
	})

	t.Run("control: the cache holds the target", func(t *testing.T) {
		deliver(t, cached)
		if lines := unreadLines(cached); len(lines) != 0 {
			t.Fatalf("the delivery to %s logged %v, want no line: the cache answered with no read", cached, lines)
		}
	})

	t.Run("case: the bucket does not answer the read", func(t *testing.T) {
		item := deliver(t, unread)
		lines := unreadLines(unread)
		if len(lines) != 1 {
			t.Fatalf("the delivery to %s logged %d lines %q, want 1:\n%s", unread, len(lines), unreadLine, harness.logs.String())
		}
		assertRecordFields(t, lines[0], map[string]any{
			"level":    "WARN",
			"event_id": item.EventID,
			"bound":    float64(deliverySessionReadTimeout),
		})
		assertRecordErrorCarries(t, lines[0], failure.Error())
	})
}

type unplaceableDeliveryRun struct {
	harness    listenerDeliveryHarness
	item       contracts.Envelope
	exceptions *natsgo.Subscription
	consumer   string
	seq        uint64
}

func unplaceableHarness(t *testing.T) listenerDeliveryHarness {
	t.Helper()
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t))))
	harness.config.clock = heldToTheGiveUp(t)
	harness.config = wireTestRoleForwarder(t, harness.config)
	harness.handler = durableTestHandler(t, harness.config)
	return harness
}

func watchHarnessAcks(t *testing.T) *ackWatch {
	t.Helper()
	return watchAcks(t, testnats.URL(t))
}

func startUnplaceableDelivery(t *testing.T, harness listenerDeliveryHarness, cfg listenerDeliveryHandlerConfig, target string) unplaceableDeliveryRun {
	t.Helper()
	if cfg.clock == nil {
		cfg.clock = heldToTheGiveUp(t)
	}
	return startDeliveryThrough(t, harness, jetStreamDeliveryHandler(cfg), target)
}

func startDeliveryThrough(t *testing.T, harness listenerDeliveryHarness, handler natsgo.MsgHandler, target string) unplaceableDeliveryRun {
	t.Helper()
	return startEnvelopeDeliveryThrough(t, harness, handler, target, listenerTestEnvelope(contracts.LegacyAgentSubject(target), "unplaceable-"+target))
}

func startEnvelopeDeliveryThrough(t *testing.T, harness listenerDeliveryHarness, handler natsgo.MsgHandler, target string, item contracts.Envelope) unplaceableDeliveryRun {
	t.Helper()
	return startStoredDeliveryThrough(t, harness, handler, target, item.Topic, item, nil)
}

func startStoredDeliveryThrough(t *testing.T, harness listenerDeliveryHarness, handler natsgo.MsgHandler, target, subject string, item contracts.Envelope, header natsgo.Header) unplaceableDeliveryRun {
	t.Helper()
	exceptions, err := harness.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + subject)
	if err != nil {
		t.Fatalf("subscribe the exception probe for %s: %v", subject, err)
	}
	t.Cleanup(func() { _ = exceptions.Unsubscribe() })
	if err := harness.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the exception probe: %v", err)
	}
	control := item
	control.Topic = subject
	if err := publishDeliveryException(harness.client, control, "delivery_failed", ""); err != nil {
		t.Fatalf("control: publish an exception on %s's lane: %v", subject, err)
	}
	if _, err := exceptions.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("control: the exception probe for %s did not read the exception published on its lane: %v", subject, err)
	}
	var seq uint64
	switch {
	case header != nil:
		ack, err := harness.client.JS().PublishMsg(&natsgo.Msg{Subject: subject, Data: marshalListenerEnvelope(t, item), Header: header})
		if err != nil {
			t.Fatalf("store %s on %s with its headers: %v", item.EventID, subject, err)
		}
		seq = ack.Sequence
	case subject == item.Topic:
		ack, err := harness.client.PublishAckWithin(testwait.Context(t), item)
		if err != nil {
			t.Fatalf("publish %s to %s: %v", item.EventID, subject, err)
		}
		seq = ack.Sequence
	default:
		ack, err := harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
		if err != nil {
			t.Fatalf("store %s on %s: %v", item.EventID, subject, err)
		}
		seq = ack.Sequence
	}

	inbox := natsgo.NewInbox()
	subscription, err := harness.client.Conn.Subscribe(inbox, handler)
	if err != nil {
		t.Fatalf("subscribe the delivery handler on %s: %v", inbox, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := harness.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the delivery subscription: %v", err)
	}

	consumer := "listener-" + strings.ReplaceAll(target, "_", "-")
	config := natsgo.ConsumerConfig{Durable: consumer, DeliverSubject: inbox}
	applyListenerConsumerPolicy(&config, []string{subject})
	config.AckWait = time.Hour
	if _, err := harness.client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable %s over %s: %v", consumer, subject, err)
	}
	t.Cleanup(func() { _ = harness.client.JS().DeleteConsumer(bus.Stream, consumer) })
	return unplaceableDeliveryRun{harness: harness, item: item, exceptions: exceptions, consumer: consumer, seq: seq}
}

// A released Legion role's session loses its record when it stops, while its interest row still
// names the listener it registered through until the reaper stops or deletes it 10 to 20 minutes
// later. A copy on its agent subject - a person's answer Dispatch routes to it, say - then takes
// the path of a session with no record: it waits once for the agent wait, and then this listener
// reports one wake, which brings the pod back. It is never acknowledged in silence, as a copy
// whose row names another listener is, and it is never NAKed as a failed delivery. An interest
// path that failed such a copy as delivery_failed on every redelivery would report no wake, so the
// pod would stay released and the message would never reach it (#4088).
//
// The negative control is the second subtest: the same interest row over a record, one that names
// no way of receiving, is acknowledged as a skip, with no wait and no wake. So the rig takes the
// row that names this listener, and the first subtest's wake is the missing record's doing.
func TestACopyForASessionWithNoRecordWaitsOnceAndWakesEvenWhenItsInterestNamesThisListener(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, target string, entry *session.SessionEntry) (unplaceableDeliveryRun, *natsgo.Subscription, *ackWatch) {
		t.Helper()
		harness := unplaceableHarness(t)
		interest := store.Interest{SessionID: target, MachineID: harness.config.machineID}
		if _, err := harness.registry.Upsert(interest, []string{contracts.LegacyAgentSubject(target)}); err != nil {
			t.Fatalf("register %s's interest naming this listener: %v", target, err)
		}
		if entry != nil {
			if err := harness.sessions.Put(target, *entry); err != nil {
				t.Fatalf("register %s's record: %v", target, err)
			}
		}
		wakes := agentWakeProbe(t, harness)
		acks := watchHarnessAcks(t)
		cfg := harness.config
		cfg.unplaceableRetryWindow = capWait
		cfg.deferredUnplaceable = newUnplaceableDeferrals(capWait)
		return startUnplaceableDelivery(t, harness, cfg, target), wakes, acks
	}
	settled := func(t *testing.T, run unplaceableDeliveryRun, wakes *natsgo.Subscription, target string) {
		t.Helper()
		awaitDurableState(t, run.harness.client, run.consumer, 0, run.seq)
		requireEventLines(t, "the listener", run.harness.logs.String(), run.item.EventID, aloneEventLines...)
		if got := counterValue(t, metricsBody(t, run.harness), deliveredSeries("failed")); got != -1 {
			t.Errorf("%s = %d, want no series at all - the message was never failed", deliveredSeries("failed"), got)
		}
		requireNoException(t, run)
		requireNoWake(t, newWakeReporter(t.Context(), run.harness.client), wakes, wakeKindAgent, target)
	}

	t.Run("a session with no record waits once, then reports one wake", func(t *testing.T) {
		t.Parallel()
		const target = "ses_interest_no_record"
		run, wakes, acks := start(t, target, nil)
		harness := run.harness

		first := acks.answer(t, run.consumer, run.seq, 1)
		if !first.waited(capWait) {
			t.Fatalf("the handler sent %s to the first delivery, want a NAK asking the server to wait the agent wait, %s", first, capWait)
		}
		if got := counterValue(t, metricsBody(t, harness), nakedCounter); got != 1 {
			t.Fatalf("%s = %d once the first delivery was sent back, want 1", nakedCounter, got)
		}
		if got := len(deliveryRecords(t, harness.logs.String(), "listener agent wake reported")); got != 0 {
			t.Fatalf("%d wake lines at the first delivery, want none - the message waits first, whatever its interest row names:\n%s", got, harness.logs.String())
		}
		acks.redeliverNow(t, first)
		if second := acks.answer(t, run.consumer, run.seq, 2); !second.acknowledged() {
			t.Fatalf("the handler sent %s to the redelivery, want the acknowledgement of a reported wake", second)
		}
		logs := harness.logs.String()
		reports := deliveryRecords(t, logs, "listener agent wake reported")
		if len(reports) != 1 || reports[0].Level != "INFO" || reports[0].SessionID != target || reports[0].EventID != run.item.EventID || reports[0].Topic != run.item.Topic {
			t.Fatalf("want one INFO wake line naming %s, event %s and topic %s, got %+v:\n%s", target, run.item.EventID, run.item.Topic, reports, logs)
		}
		body := metricsBody(t, harness)
		if got := counterValue(t, body, deliveredSeries("wake_reported")); got != 1 {
			t.Fatalf("%s = %d, want 1:\n%s", deliveredSeries("wake_reported"), got, body)
		}
		if got := counterValue(t, body, nakedCounter); got != 1 {
			t.Fatalf("%s = %d, want 1 - the one wait's NAK and no other:\n%s", nakedCounter, got, body)
		}
		awaitWake(t, wakes, wakeKindAgent, target)
		settled(t, run, wakes, target)
	})

	t.Run("a record that names no way of receiving is acknowledged, with no wait and no wake", func(t *testing.T) {
		t.Parallel()
		const target = "ses_interest_no_way_to_receive"
		run, wakes, acks := start(t, target, &session.SessionEntry{MachineID: "test-machine"})
		harness := run.harness

		if answer := acks.answer(t, run.consumer, run.seq, 1); !answer.acknowledged() {
			t.Fatalf("the handler sent %s to the delivery, want an acknowledgement - a session with a record is not waited for", answer)
		}
		if got := counterValue(t, metricsBody(t, harness), deliveredSeries("skipped")); got != 1 {
			t.Fatalf("%s = %d, want 1 - the delivery is acknowledged as a skip", deliveredSeries("skipped"), got)
		}
		if got := len(deliveryRecords(t, harness.logs.String(), "listener agent wake reported")); got != 0 {
			t.Fatalf("%d wake lines, want none:\n%s", got, harness.logs.String())
		}
		if got := counterValue(t, metricsBody(t, harness), nakedCounter); got != -1 {
			t.Fatalf("%s = %d, want no series at all - a session with a record is not waited for", nakedCounter, got)
		}
		settled(t, run, wakes, target)
	})

	t.Run("a session with no record reports one wake though the stream acknowledges it late", func(t *testing.T) {
		t.Parallel()
		const target = "ses_interest_no_record_late"
		harness, client, proxy, acks := lateAcknowledgementRig(t)
		cfg := harness.config
		cfg.unplaceableRetryWindow = capWait
		cfg.deferredUnplaceable = newUnplaceableDeferrals(capWait)
		run := startUnplaceableDelivery(t, harness, cfg, target)
		first := acks.answer(t, run.consumer, run.seq, 1)
		if !first.waited(capWait) {
			t.Fatalf("the handler sent %s to the first delivery, want a NAK asking the server to wait the agent wait, %s", first, capWait)
		}
		freezeRepliesAtWakeReport(t, proxy, target)
		acks.redeliverNow(t, first)
		lateAcknowledgement(t, client, proxy)
		if second := acks.answer(t, run.consumer, run.seq, 2); !second.acknowledged() {
			t.Fatalf("the handler sent %s to the redelivery, whose report the stream stored and acknowledged late, want the acknowledgement of a reported wake", second)
		}
		awaitDurableState(t, client, run.consumer, 0, run.seq)
		if got := storedWakeCount(t, client); got != 1 {
			t.Errorf("the stream holds %d wake reports, want the one the redelivery stored", got)
		}
	})

	t.Run("control: a followed topic of a session with no record counts one failed delivery", func(t *testing.T) {
		t.Parallel()
		harness := unplaceableHarness(t)
		const target = "ses_interest_no_record_followed"
		item := listenerTestEnvelope("notifications.github.owner.repo.issue.1", "no-record-followed-topic")
		if _, err := harness.registry.Upsert(store.Interest{SessionID: target, MachineID: harness.config.machineID}, []string{item.Topic}); err != nil {
			t.Fatalf("register %s's interest in %s: %v", target, item.Topic, err)
		}
		harness.handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
		if body := metricsBody(t, harness); counterValue(t, body, deliveredSeries("failed")) != 1 {
			t.Fatalf("%s is not 1 for a followed topic of a session with no record:\n%s", deliveredSeries("failed"), body)
		}
	})
}

func preloadDeferrals(t *testing.T, set *unplaceableDeferrals, n int) {
	t.Helper()
	for i := range n {
		if !set.take(math.MaxUint64 - uint64(i)) {
			t.Fatalf("preloading slot %d of %d was refused: the set's cap is %d", i+1, n, unplaceableDeferralCap)
		}
	}
}

const capWait = time.Hour

// The cap is what keeps this listener's waiting messages from taking the durable's whole pending
// budget: a message that waits is NAKed rather than ACKed, so it holds one of
// consumerMaxAckPending slots for the whole wait, and enough of them at once would stall this
// machine's durable for every topic. At the cap, a message every other bound would hold back
// reports its wake at once instead. The negative control is the sibling subtest: one slot short of
// the cap, the same message on the same rig waits, so the report above is the cap's doing and not
// the rig's.
func TestUnplaceableDeferralsStopAtTheirCap(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, target string, preload int) (unplaceableDeliveryRun, *unplaceableDeferrals, *natsgo.Subscription, *ackWatch) {
		t.Helper()
		harness := unplaceableHarness(t)
		cfg := harness.config
		cfg.unplaceableRetryWindow = capWait
		held := newUnplaceableDeferrals(capWait)
		preloadDeferrals(t, held, preload)
		cfg.deferredUnplaceable = held
		wakes := agentWakeProbe(t, harness)
		acks := watchHarnessAcks(t)
		return startUnplaceableDelivery(t, harness, cfg, target), held, wakes, acks
	}

	t.Run("a message that finds the cap reached reports its wake at once", func(t *testing.T) {
		t.Parallel()
		const target = "ses_cap_reached"
		run, held, wakes, acks := start(t, target, unplaceableDeferralCap)
		harness := run.harness

		if answer := acks.answer(t, run.consumer, run.seq, 1); !answer.acknowledged() {
			t.Fatalf("the handler sent %s to the delivery that found the cap reached, want the acknowledgement of a wake reported at once", answer)
		}
		awaitWake(t, wakes, wakeKindAgent, target)
		logs := harness.logs.String()
		reports := deliveryRecords(t, logs, "listener agent wake reported")
		if len(reports) != 1 || reports[0].Level != "INFO" || reports[0].SessionID != target || reports[0].EventID != run.item.EventID || reports[0].Topic != run.item.Topic {
			t.Fatalf("want one INFO wake line naming %s, event %s and topic %s, got %+v:\n%s", target, run.item.EventID, run.item.Topic, reports, logs)
		}
		refused := linesIn(logs, agentWaitUnheldLine, map[string]any{"session_id": target, "event_id": run.item.EventID, "reason": "deferral_cap", "level": "WARN"})
		if len(refused) != 1 {
			t.Fatalf("want one WARN %q naming %s, event %s and the cap, got %v:\n%s", agentWaitUnheldLine, target, run.item.EventID, refused, logs)
		}
		if got := held.size(); got != unplaceableDeferralCap {
			t.Fatalf("the set holds %d slots after the report, want the %d it started with - a message that did not wait takes no slot", got, unplaceableDeferralCap)
		}
		body := metricsBody(t, harness)
		if got := counterValue(t, body, nakedCounter); got != -1 {
			t.Fatalf("%s = %d, want no series at all - a message that reports on its first delivery is never NAKed:\n%s", nakedCounter, got, body)
		}
		if got := counterValue(t, body, deliveredSeries("wake_reported")); got != 1 {
			t.Fatalf("%s = %d, want 1:\n%s", deliveredSeries("wake_reported"), got, body)
		}
		awaitDurableState(t, harness.client, run.consumer, 0, run.seq)
		requireNoException(t, run)
	})

	t.Run("the last slot under the cap still waits", func(t *testing.T) {
		t.Parallel()
		run, held, _, acks := start(t, "ses_cap_last_slot", unplaceableDeferralCap-1)
		harness := run.harness

		if answer := acks.answer(t, run.consumer, run.seq, 1); !answer.waited(capWait) {
			t.Fatalf("the handler sent %s to the delivery in the last slot, want a NAK asking the server to wait the agent wait, %s", answer, capWait)
		}
		if got := counterValue(t, metricsBody(t, harness), nakedCounter); got != 1 {
			t.Fatalf("%s = %d once the delivery in the last slot was sent back, want 1", nakedCounter, got)
		}
		if got := held.size(); got != unplaceableDeferralCap {
			t.Fatalf("the set holds %d slots after the wait began, want the cap of %d - the wait takes the last slot", got, unplaceableDeferralCap)
		}
		logs := harness.logs.String()
		if got := len(deliveryRecords(t, logs, "listener agent wake reported")); got != 0 {
			t.Fatalf("%d wake lines one slot under the cap, want none - the message waits:\n%s", got, logs)
		}
		if refused := linesIn(logs, agentWaitUnheldLine, nil); len(refused) != 0 {
			t.Fatalf("one slot under the cap the listener wrote %v, want no cap refusal - the message waits:\n%s", refused, logs)
		}
		if got := counterValue(t, metricsBody(t, harness), deliveredSeries("wake_reported")); got != -1 {
			t.Fatalf("%s = %d while the message waits, want no series at all", deliveredSeries("wake_reported"), got)
		}
	})
}

// A redelivery gives its slot back. The set (unplaceableDeferrals) holds the messages this
// listener holds back for the agent wait right now, so a slot that is taken and never released is
// a slot gone until its expiry (unplaceableDeferralExpiry): after unplaceableDeferralCap waits
// inside that time the listener would hold back nothing more until the oldest expired, and every
// message to a session with no record would report its wake at once meanwhile, with nothing
// saying why. Nothing else pins it: the cap's own test preloads the set and reads it back after
// one decision, and every other test runs with the set nearly empty, far from the cap.
//
// Each run starts one slot under the cap, so the message holds the last slot while it waits, and
// the set is read at both ends: at the cap while the message waits, and back at the slot below it
// once the redelivery has settled the message. Without the release the message's slot outlives
// it. The redelivery is settled two ways: it reports the wake, or the durable acknowledges it
// before it decodes it, because the session registered during the wait. The wait is capWait, and
// the row asks the server for the redelivery itself (ackWatch.redeliverNow) once it has read the
// set during the wait and registered the session, so neither races the redelivery.
func TestARedeliveryGivesItsDeferralSlotBack(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, target string) (unplaceableDeliveryRun, *unplaceableDeferrals, *ackWatch, ackRecord) {
		t.Helper()
		harness := unplaceableHarness(t)
		cfg := harness.config
		cfg.unplaceableRetryWindow = capWait
		held := newUnplaceableDeferrals(capWait)
		preloadDeferrals(t, held, unplaceableDeferralCap-1)
		cfg.deferredUnplaceable = held
		acks := watchHarnessAcks(t)
		run := startUnplaceableDelivery(t, harness, cfg, target)
		first := acks.answer(t, run.consumer, run.seq, 1)
		if !first.waited(capWait) {
			t.Fatalf("the handler sent %s to the first delivery, want a NAK asking the server to wait the agent wait, %s", first, capWait)
		}
		if got := counterValue(t, metricsBody(t, harness), nakedCounter); got != 1 {
			t.Fatalf("%s = %d once the first delivery was sent back, want 1", nakedCounter, got)
		}
		if got := held.size(); got != unplaceableDeferralCap {
			t.Fatalf("the set holds %d slots while the message waits, want the cap of %d - the message holds exactly one slot", got, unplaceableDeferralCap)
		}
		return run, held, acks, first
	}

	t.Run("a redelivery that reports the wake", func(t *testing.T) {
		t.Parallel()
		run, held, acks, first := start(t, "ses_slot_released_by_report")
		acks.redeliverNow(t, first)
		if second := acks.answer(t, run.consumer, run.seq, 2); !second.acknowledged() {
			t.Fatalf("the handler sent %s to the redelivery, want the acknowledgement of a reported wake", second)
		}
		if got := len(deliveryRecords(t, run.harness.logs.String(), "listener agent wake reported")); got != 1 {
			t.Fatalf("%d wake lines once the redelivery was acknowledged, want its one:\n%s", got, run.harness.logs.String())
		}
		if got := held.size(); got != unplaceableDeferralCap-1 {
			t.Fatalf("the set holds %d slots after the report, want the %d the run started with - a message no longer held must leave no slot behind",
				got, unplaceableDeferralCap-1)
		}
	})

	t.Run("a redelivery the durable acknowledges before it decodes it", func(t *testing.T) {
		t.Parallel()
		const target = "ses_slot_released_by_registration"
		run, held, acks, first := start(t, target)
		harness := run.harness
		if err := harness.sessions.Put(target, session.SessionEntry{
			SelfSubscribed: true, MachineID: "test-machine",
		}); err != nil {
			t.Fatalf("register %s during the wait: %v", target, err)
		}
		if _, state := harness.sessions.Lookup(target); !notGone(state) {
			t.Fatalf("the session cache answers %s as %v once it registered: the redelivery would be decoded", target, state)
		}
		acks.redeliverNow(t, first)
		if second := acks.answer(t, run.consumer, run.seq, 2); !second.acknowledged() {
			t.Fatalf("the handler sent %s to the redelivery, want the acknowledgement of a session that registered", second)
		}
		if got := counterValue(t, metricsBody(t, harness), deliveredSeries("skipped")); got != 1 {
			t.Fatalf("%s = %d once the redelivery was acknowledged, want 1 - it is acknowledged as a skip", deliveredSeries("skipped"), got)
		}
		if got := held.size(); got != unplaceableDeferralCap-1 {
			t.Fatalf("the set holds %d slots after the durable acknowledged the redelivery, want the %d the run started with - an early acknowledgement must give the slot back too",
				got, unplaceableDeferralCap-1)
		}
		if got := len(deliveryRecords(t, harness.logs.String(), "listener agent wake reported")); got != 0 {
			t.Fatalf("%d wake lines for a session that registered during the wait, want none:\n%s", got, harness.logs.String())
		}
	})
}

// A redelivery this listener never held back gives no slot back. Only a message this listener
// held back holds a slot, so only that message's next delivery may return one: a redelivery an
// expired AckWait produced, or one another reader's NAK asked for, is no sign a slot was ever
// taken for it. A release on every redelivery gives back slots it never took, until the budget
// reads empty while the listener is holding its whole cap, and the cap bounds nothing.
//
// The NAK here is the run's own, put in front of the listener's handler: it takes the message's
// first delivery and asks for it again at once, so the handler's first sight of the message is
// delivery 2, a redelivery it never held back. A later delivery has spent its one wait, so it
// reports the wake at once and takes no slot, whether or not one is free. The set starts with
// other messages' slots: a release keyed on the message returns none of them, and the set reads
// what it started with after the report.
func TestARedeliveryThisListenerNeverDeferredGivesNoSlotBack(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, target string, preload int) (unplaceableDeliveryRun, *unplaceableDeferrals, *ackWatch) {
		t.Helper()
		harness := unplaceableHarness(t)
		cfg := harness.config
		cfg.unplaceableRetryWindow = capWait
		held := newUnplaceableDeferrals(capWait)
		preloadDeferrals(t, held, preload)
		cfg.deferredUnplaceable = held
		handler := jetStreamDeliveryHandler(cfg)
		acks := watchHarnessAcks(t)
		var firstTaken atomic.Bool
		run := startDeliveryThrough(t, harness, func(msg *natsgo.Msg) {
			if firstTaken.CompareAndSwap(false, true) {
				if err := msg.Nak(); err != nil {
					t.Errorf("NAK the first delivery of %s: %v", target, err)
				}
				return
			}
			handler(msg)
		}, target)
		return run, held, acks
	}

	for _, tc := range []struct {
		name    string
		target  string
		preload int
	}{
		{"at the cap, the redelivery reports its wake and every slot stays held", "ses_untaken_release_at_cap", unplaceableDeferralCap},
		{"one slot under the cap, the redelivery reports its wake and takes no slot", "ses_untaken_release_last_slot", unplaceableDeferralCap - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run, held, acks := start(t, tc.target, tc.preload)
			harness := run.harness
			if second := acks.answer(t, run.consumer, run.seq, 2); !second.acknowledged() {
				t.Fatalf("the handler sent %s to the redelivery, want the acknowledgement of a wake reported at once - its one wait is spent", second)
			}
			if got := len(deliveryRecords(t, harness.logs.String(), "listener agent wake reported")); got != 1 {
				t.Fatalf("%d wake lines once the redelivery was acknowledged, want its one:\n%s", got, harness.logs.String())
			}
			if got := held.size(); got != tc.preload {
				t.Fatalf("the set holds %d slots after the redelivery, want the %d it started with - the redelivery gave back a slot it never took, or took one it does not wait for", got, tc.preload)
			}
			if got := counterValue(t, metricsBody(t, harness), nakedCounter); got != -1 {
				t.Fatalf("%s = %d, want no series at all - the handler NAKed a redelivery whose wait is spent", nakedCounter, got)
			}
		})
	}
}
