package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/goroutinetest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	natsgo "github.com/nats-io/nats.go"
)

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
	want := []string{
		"notifications.agent.*." + sessionID, contracts.LegacyAgentSubject(sessionID), "notifications.dispatch.agent.*." + sessionID,
		"notifications.envoy.brokerwake." + sessionID, "notifications.envoy.notice.*." + sessionID,
		"notifications.github._._.merge_state." + sessionID + ".>", uncaptured, captured,
	}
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
	if ledgerDelivered(t, harness.config, bus.MsgIDKey(item).String(), sessionID) || ledgerAttempted(t, harness.config, bus.MsgIDKey(item).String(), sessionID) {
		t.Fatalf("the fan-out recorded %s, which it handed the message to nobody for", sessionID)
	}
}

func exceptionReportMsgID(item contracts.Envelope, recipient, reason string) string {
	key := bus.DeliveryExceptionDedupePrefix + deliveryExceptionID(item.EventID, recipient, reason)
	return bus.KeyedMsgID(contracts.Envelope{Source: "envoy", DedupeKey: key}, bus.ExceptionTopicPrefix+item.Topic)
}

func exceptionReporter(t *testing.T, client *bus.Client, clk clock.Clock) func(item contracts.Envelope, reason, recipient string) error {
	t.Helper()
	cfg := listenerDeliveryHandlerConfig{client: client, logger: logging.NewWithWriter("test", io.Discard), reports: newTestReportKeeper(t, clk)}
	return func(item contracts.Envelope, reason, recipient string) error {
		report, ok := newExceptionReport(cfg, reportKindDelivery, item, reason, recipient, 0, nil)
		if !ok {
			return fmt.Errorf("make the delivery exception of %s", item.EventID)
		}
		return report.send(context.Background())
	}
}

// A delivery exception on a lane only the deployed stream captures is stored under its report's
// one id (exceptionReportMsgID), so the stream keeps one copy however many times one report is
// raised for the same event and recipient: a redelivery, or another pod reading the same message
// after a take-over. Each raise is one try of the listener's report (newExceptionReport). Judged on
// the subjects this build compiles, the lane would go over core NATS, under no message id, and
// every raise would be kept.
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
	report := exceptionReporter(t, client, clock.Real())
	for range 2 {
		if err := report(item, reason, recipient); err != nil {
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
// its report's one id too: the listener's report (newExceptionReport) publishes through
// bus.Client.PublishAckAsKeptFor, which judges the lane as its transport does
// (bus.Client.PublishTakesJetStream): on a read of the subjects again where the client's own leave
// the lane uncaptured, made here because no read of them has ended in the last 250 ms and none is
// in flight, and not on the subjects its client holds, which the row proves stale before the
// exception. Inside that gap, or while a read younger than 2 s is in flight, the transport reads
// nothing and answers on the subjects held. The same report raised twice is stored once, under
// exceptionReportMsgID.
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
	report := exceptionReporter(t, client, clock.Real())
	for range 2 {
		if err := report(item, reason, recipient); err != nil {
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

// Hold nats.go's lock before the reread reaches NATS so its request deadline has not started.
// The exception must join the older read within its own publish budget, even while the core
// resend holds the bus client's lock. A judgement that falls back to the stale subjects sends
// over core NATS and leaves no Nats-Msg-Id on the stored message.
func TestADeliveryExceptionIsPublishedOnTheOneJudgementOfItsLane(t *testing.T) {
	t.Parallel()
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
	fake := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1),
		bus.WithClock(fake), bus.WithSubjectsRereadClock(fake), bus.WithKeepClock(fake),
		bus.WithStreamSubjectsRefresh(time.Hour))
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

	nc := client.Connection()
	release := hold.HoldWriteLock(t, nc)
	defer release()
	if t.Failed() {
		return
	}
	ids := make(chan uint64, 1)
	resent := make(chan error, 1)
	go func() {
		ids <- goroutinetest.ID()
		resent <- client.ResendRefusedCore()
	}()
	resendID := testwait.Receive(t, "the core resend goroutine to start", ids)
	testwait.UntilBeforeAnswer(t, "the core resend to hold the bus lock while waiting for NATS", "the core resend", resent, func() (string, bool) {
		trace, _ := goroutinetest.Trace(resendID)
		header, _, _ := strings.Cut(trace, "\n")
		return trace, strings.Contains(header, "[sync.RWMutex.RLock") && strings.Contains(trace, ".(*Conn).Status(")
	})

	advance := subjectsReadJoined + time.Second
	probeCtx, cancel := fake.WithTimeout(testwait.Context(t), advance)
	defer cancel()
	probe := make(chan bool, 1)
	go func() {
		ids <- goroutinetest.ID()
		probe <- client.PublishTakesJetStream(probeCtx, lane)
	}()
	probeID := testwait.Receive(t, "the first transport judgement goroutine to start", ids)
	awaitDeployedSubjectsJoin(t, probeID, "the first transport judgement", probe)
	fake.Advance(subjectsReadJoined + time.Nanosecond)

	item := listenerTestEnvelope(topic, "exception-judged-lane")
	report := exceptionReporter(t, client, fake)
	published := make(chan error, 1)
	go func() {
		ids <- goroutinetest.ID()
		published <- report(item, reason, recipient)
	}()
	publishID := testwait.Receive(t, "the exception publish goroutine to start", ids)
	awaitDeployedSubjectsJoin(t, publishID, "the exception publish", published)
	fake.Advance(advance)
	if takesJetStream := testwait.Receive(t, "the first transport judgement to run out of time", probe); takesJetStream || probeCtx.Err() != context.DeadlineExceeded {
		t.Fatalf("the first judgement after its budget: JetStream=%t, context=%v; want core NATS at the deadline", takesJetStream, probeCtx.Err())
	}
	awaitDeployedSubjectsJoin(t, publishID, "the exception publish after the first judgement's deadline", published)
	testnats.RequireLockHeld(t, nc)
	release()
	if err := testwait.Receive(t, "the delivery exception to be published after the locks are released", published); err != nil {
		t.Fatalf("publish the delivery exception: %v", err)
	}
	if err := testwait.Receive(t, "the core resend to return after the locks are released", resent); err != nil {
		t.Fatalf("resend refused core subscriptions: %v", err)
	}
	if !client.DeployedStreamCaptures(lane) {
		t.Fatalf("the listener did not keep the read that captured %s", lane)
	}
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

func awaitDeployedSubjectsJoin[T any](t *testing.T, id uint64, call string, answered <-chan T) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, call+" to wait for the in-flight subjects read", call, answered, func() (string, bool) {
		trace, _ := goroutinetest.Trace(id)
		header, _, _ := strings.Cut(trace, "\n")
		return trace, strings.Contains(header, "[select") && strings.Contains(trace, ".(*Client).rereadForTransport(")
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
	deployNewerBuildsStreamOf(t, url, append(bus.StreamCarriedSubjects(), extra...))
}

func deployNewerBuildsStreamOf(t *testing.T, url string, subjects []string) {
	t.Helper()
	conn := testnats.Connect(t, url)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream to create the newer build's stream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name:      bus.Stream,
		Subjects:  subjects,
		Retention: natsgo.LimitsPolicy,
		Discard:   natsgo.DiscardNew,
		Storage:   natsgo.FileStorage,
		Metadata:  map[string]string{bus.StreamIDMetadataKey: id.New(), "dispatch.stream-generation": "1000000"},
	}); err != nil {
		t.Fatalf("the newer build creates %s: %v", bus.Stream, err)
	}
}
