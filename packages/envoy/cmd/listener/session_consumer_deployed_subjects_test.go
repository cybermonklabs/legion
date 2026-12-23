package main

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// If this test fails because it is brittle, delete it.
func TestSessionConsumerFiltersOnATopicOnlyTheDeployedStreamCaptures(t *testing.T) {
	t.Parallel()
	const (
		sessionID  = "ses_deployed_subject"
		newer      = "notifications.x.>"
		captured   = "notifications.x.y"
		uncaptured = "notifications.lxspec.probe.all"
	)
	for _, topic := range []string{captured, uncaptured} {
		if bus.StreamCaptures(topic) {
			t.Fatalf("this build compiles a subject capturing %s; the test needs one it does not", topic)
		}
	}
	url := testnats.URL(t)
	deployNewerBuildsStream(t, url, newer)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	if client.ReachesNoSession(captured) {
		t.Fatalf("the listener's client judges %s on the subjects it compiles, not on the deployed stream's", captured)
	}
	rig := newSessionConsumerRigOn(t, client, url)

	raw := rig.post(t, "/v1/interests/subscribe", `{"session_id":"`+sessionID+`","self_subscribed":true,
		"topics":["`+captured+`","`+uncaptured+`"],"delivery":{"consumer":true,"epoch":"e"}}`)
	var answer interestSubscribeAnswer
	if err := json.Unmarshal([]byte(raw), &answer); err != nil {
		t.Fatalf("decode the registration's answer %s: %v", raw, err)
	}
	if want := []string{listenerwire.UncapturedTopicWarning(uncaptured, sessionID)}; !slices.Equal(answer.Warnings, want) {
		t.Fatalf("warnings = %q, want only %q: %s is captured by the deployed stream and %s by no stream", answer.Warnings, want, captured, uncaptured)
	}
	if !slices.Contains(answer.Topics, captured) || !slices.Contains(answer.Topics, uncaptured) {
		t.Fatalf("answered topics = %v, want %s and %s among them", answer.Topics, captured, uncaptured)
	}
	want := []string{"notifications.agent.*." + sessionID, contracts.LegacyAgentSubject(sessionID), uncaptured, captured}
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("consumer filters %v, want %v: the filter must carry every topic the registration stored", got, want)
	}

	rig.store(t, captured)
	rig.awaitPending(t, sessionID, 1)
}

func TestFanoutLeavesATopicOnlyTheDeployedStreamCapturesToTheSessionsConsumer(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_deployed_fanout"
		topic     = "notifications.x.y"
	)
	if bus.StreamCaptures(topic) {
		t.Fatalf("this build compiles a subject capturing %s; the test needs one it does not", topic)
	}
	harness := newListenerDeliveryHarnessOn(t, connectToNewerBuildsStream(t, "notifications.x.>"))
	harness.registerConsumerTarget(t, sessionID, topic, nil)
	if _, state := harness.sessions.Lookup(sessionID); state != session.Live {
		t.Fatalf("session %s reads %s before the delivery, want live", sessionID, state)
	}
	item := listenerTestEnvelope(topic, "fanout-deployed-subject")
	probe := exceptionProbe(t, harness.client)

	harness.coreHandler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush what the fan-out published: %v", err)
	}

	body := metricsBody(t, harness)
	if got := counterValue(t, body, deliveredSeries("skipped")); got != 1 {
		t.Fatalf("%s = %d, want 1 - the session's own consumer holds %s:\n%s", deliveredSeries("skipped"), got, topic, body)
	}
	if got := counterValue(t, body, deliveredSeries("failed")); got != -1 {
		t.Fatalf("%s = %d, want no series at all - the session's consumer relays the message:\n%s", deliveredSeries("failed"), got, body)
	}
	noException(t, probe)
	if ledgerDelivered(t, harness.config, item.DedupeKey, sessionID) || ledgerAttempted(t, harness.config, item.DedupeKey, sessionID) {
		t.Fatalf("the fan-out recorded %s, which it handed the message to nobody for", sessionID)
	}
}

func exceptionReportMsgID(item contracts.Envelope, recipient, reason string) string {
	return bus.ForwardMsgID(bus.DeliveryExceptionDedupePrefix+deliveryExceptionID(item.EventID, recipient, reason), bus.ExceptionTopicPrefix+item.Topic)
}

// A delivery exception on a lane only the deployed stream captures is stored under its report's
// one id (exceptionReportMsgID), so the stream keeps one copy however many times one report is
// raised for the same event and recipient: a redelivery, or another pod reading the same message
// after a take-over. Judged on the subjects this build compiles, the lane would go over core NATS,
// under no message id, and every raise would be kept.
func TestADeliveryExceptionOnALaneOnlyTheDeployedStreamCapturesIsStoredOnce(t *testing.T) {
	t.Parallel()
	const (
		topic     = "notifications.x.y"
		lane      = bus.ExceptionTopicPrefix + topic
		reason    = "delivery_failed"
		recipient = "ses_deployed_exception"
	)
	if bus.StreamCaptures(lane) {
		t.Fatalf("this build compiles a subject capturing %s; the test needs one it does not", lane)
	}
	client := connectToNewerBuildsStream(t, bus.ExceptionTopicPrefix+"notifications.x.>")
	item := listenerTestEnvelope(topic, "exception-deployed-lane")
	for range 2 {
		if err := publishDeliveryException(client, item, reason, recipient); err != nil {
			t.Fatalf("publish the delivery exception: %v", err)
		}
	}
	js := client.JS()
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: lane})
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	if got := info.State.Subjects[lane]; got != 1 {
		t.Fatalf("the stream holds %d exceptions on %s, want 1", got, lane)
	}
	stored, err := js.GetLastMsg(bus.Stream, lane)
	if err != nil {
		t.Fatalf("read the exception on %s: %v", lane, err)
	}
	if got, want := stored.Header.Get(natsgo.MsgIdHdr), exceptionReportMsgID(item, recipient, reason); got != want {
		t.Fatalf("stored message id = %q, want %q", got, want)
	}
}

// A delivery exception on a lane only a subject added since the listener last read the deployed
// stream's subjects captures - a newer build's start adding its own during a roll - is stored under
// its report's one id too: publishDeliveryException publishes through bus.Client.Publish, which
// judges the lane as its transport does (bus.Client.PublishTakesJetStream): on a read of the
// subjects again where the client's own leave the lane uncaptured, made here because no read of
// them has ended in the last 250 ms and none is in flight, and not on the subjects its client
// holds, which the row proves stale before the exception. Inside that gap, or while a read younger
// than 2 s is in flight, the transport reads nothing and answers on the subjects held. The same
// report raised twice is stored once, under exceptionReportMsgID.
//
// Judged on the subjects the client held, the first exception went over core NATS, and the stream
// stored it under no message id; no read was made, so the second was judged on the same subjects
// and stored the same way: two copies.
func TestADeliveryExceptionOnALaneAddedSinceTheLastReadIsStoredOnce(t *testing.T) {
	t.Parallel()
	const (
		topic     = "notifications.x.z"
		lane      = bus.ExceptionTopicPrefix + topic
		added     = bus.ExceptionTopicPrefix + "notifications.x.>"
		reason    = "delivery_failed"
		recipient = "ses_added_exception"
	)
	if bus.StreamCaptures(lane) {
		t.Fatalf("this build compiles a subject capturing %s; the test needs one it does not", lane)
	}
	client := connectToNewerBuildsStream(t)
	js := client.JS()
	addStreamSubject(t, js, added)
	if client.DeployedStreamCaptures(lane) {
		t.Fatalf("the listener judged %s captured before reading the stream's subjects again; the row needs a stale read", lane)
	}

	item := listenerTestEnvelope(topic, "exception-added-lane")
	for range 2 {
		if err := publishDeliveryException(client, item, reason, recipient); err != nil {
			t.Fatalf("publish the delivery exception: %v", err)
		}
	}
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: lane})
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	if got := info.State.Subjects[lane]; got != 1 {
		t.Fatalf("the stream holds %d exceptions on %s after the same report was raised twice, want 1: they were stored under two message ids, or none", got, lane)
	}
	stored, err := js.GetLastMsg(bus.Stream, lane)
	if err != nil {
		t.Fatalf("read the exception on %s: %v", lane, err)
	}
	if got, want := stored.Header.Get(natsgo.MsgIdHdr), exceptionReportMsgID(item, recipient, reason); got != want {
		t.Fatalf("stored message id = %q, want %q", got, want)
	}
}

const subjectsReadJoined = 2 * time.Second

// A delivery exception is published on the one judgement of its lane that its publish makes
// (bus.Client.Publish: PublishTakesJetStream, then PublishAckOn on that answer), and that judgement
// waits, within the publish's own bound, for a read of the deployed stream's subjects already in
// flight. Here a newer build's subject that captures the lane is added after the client read the
// stream's subjects, and the client's read of them again is in flight past 2 s: another publish of
// the lane started it while nats.go's connection lock was held, as
// testnats.HandshakeHold.HoldWriteLock holds it, and the read first reads the connection's status,
// which waits for that lock, so its own 2 s bound has not begun (bus.Client's startRereadLocked).
// The client's ResendRefusedCore, the send the self-health probe makes on a role lane it finds
// inactive (checkRoleLane), holds the client's own lock meanwhile: it reads the connection's
// status under it and so waits there for nats.go's. The read takes no client's own lock before
// its request goes out (clientOwning takes none), so it waits for nats.go's alone. The
// exception's judgement joins that read. The locks are let go 3 s after the exception began,
// inside the publish's 5 s bound, and the read lands and is kept: the client's subjects capture
// the lane, the judgement answers JetStream, and the stream stores the exception under its
// report's one id (exceptionReportMsgID).
//
// Control: a judgement made on the subjects the client held - a publish that read nothing, or
// whose bound ended before the read landed - answers core NATS, and the stream stores the
// exception under no Nats-Msg-Id. Every report publishDeliveryException raises takes Publish's
// one judgement: no agent-subject exception is raised (isControlTopic), so none is
// judged apart under a bound of its own.
func TestADeliveryExceptionIsPublishedOnTheOneJudgementOfItsLane(t *testing.T) {
	// Not parallel: the locks must be held for 3 s of the exception's publish.
	const (
		topic     = "notifications.x.judged"
		lane      = bus.ExceptionTopicPrefix + topic
		added     = bus.ExceptionTopicPrefix + "notifications.x.>"
		reason    = "delivery_failed"
		recipient = "ses_judged_exception"
	)
	if bus.StreamCaptures(lane) {
		t.Fatalf("this build compiles a subject capturing %s; the test needs one it does not", lane)
	}
	url := testnats.URL(t)
	deployNewerBuildsStream(t, url)
	hold := testnats.StartHandshakeHold(t, url)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener through the handshake hold: %v", err)
	}
	t.Cleanup(client.Close)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	addStreamSubject(t, js, added)
	if client.DeployedStreamCaptures(lane) {
		t.Fatalf("the listener judged %s captured before reading the stream's subjects again; the row needs a stale read", lane)
	}

	release := hold.HoldWriteLock(t, client.Connection())
	go func() { _ = client.ResendRefusedCore() }()
	awaitClientLockHeld(t, client)
	waits := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		client.PublishTakesJetStream(ctx, lane)
		return ctx.Err() != nil
	}
	read := time.Now()
	if !waits() {
		t.Fatal("the first publish's transport answered within its 50 ms deadline: it started no read of the subjects, or the read it started was answered under the held locks")
	}
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the read of the stream's subjects in flight to outlast 2 s", func() bool {
		return time.Since(read) > subjectsReadJoined && waits()
	})

	item := listenerTestEnvelope(topic, "exception-judged-lane")
	published := make(chan error, 1)
	began := time.Now()
	go func() { published <- publishDeliveryException(client, item, reason, recipient) }()
	time.Sleep(time.Until(began.Add(subjectsReadJoined + time.Second)))
	release()
	select {
	case err := <-published:
		if err != nil {
			t.Fatalf("publish the delivery exception: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the delivery exception was not published within 10 s of the locks' release")
	}
	testwait.Eventually(t, "the listener to keep the read of the subjects that landed during the judgement, capturing "+lane, func() bool {
		return client.DeployedStreamCaptures(lane)
	})
	requireStored(t, js, lane)
	stored, err := js.GetLastMsg(bus.Stream, lane)
	if err != nil {
		t.Fatalf("read the exception on %s: %v", lane, err)
	}
	if got, want := stored.Header.Get(natsgo.MsgIdHdr), exceptionReportMsgID(item, recipient, reason); got != want {
		t.Fatalf("the stream stored the exception on %s under Nats-Msg-Id %q, want %q: the publish's one judgement did not take the read of the deployed subjects it joined (no id is a core publish judged on the subjects held)",
			lane, got, want)
	}
}

func awaitClientLockHeld(t *testing.T, client *bus.Client) {
	t.Helper()
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the client's lock to stay held", func() bool {
		read := make(chan struct{})
		go func() {
			client.Connection()
			close(read)
		}()
		select {
		case <-read:
			return false
		case <-time.After(200 * time.Millisecond):
			return true
		}
	})
}

func connectToNewerBuildsStream(t *testing.T, extra ...string) *bus.Client {
	t.Helper()
	url := testnats.URL(t)
	deployNewerBuildsStream(t, url, extra...)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func deployNewerBuildsStream(t *testing.T, url string, extra ...string) {
	t.Helper()
	conn := testnats.Connect(t, url)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream to create the newer build's stream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name:      bus.Stream,
		Subjects:  append(bus.StreamCarriedSubjects(), extra...),
		Retention: natsgo.LimitsPolicy,
		Discard:   natsgo.DiscardNew,
		Storage:   natsgo.FileStorage,
		Metadata:  map[string]string{bus.StreamIDMetadataKey: id.New(), "dispatch.stream-generation": "1000000"},
	}); err != nil {
		t.Fatalf("the newer build creates %s: %v", bus.Stream, err)
	}
}
