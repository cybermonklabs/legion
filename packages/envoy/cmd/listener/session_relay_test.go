package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/pace"
)

type relayRig struct {
	*sessionConsumerRig
	relays *sessionRelays
	url    string
}

func newRelayRig(t *testing.T) *relayRig {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig.relays.setOwned(endlessTerm())
	return rig
}

func newRelayRigReceipt(t *testing.T, first, max, receipt time.Duration, configureRelay ...func(*sessionRelays)) *relayRig {
	t.Helper()
	rig := newRelayRigUnowned(t, first, max)
	rig.relays.receiptWait = receipt
	for _, configure := range configureRelay {
		configure(rig.relays)
	}
	rig.relays.setOwned(endlessTerm())
	return rig
}

func endlessTerm() *relayTerm {
	return &relayTerm{ctx: context.Background()}
}

func newRelayRigPatient(t *testing.T, configureRelay ...func(*sessionRelays)) *relayRig {
	t.Helper()
	return newRelayRigReceipt(t, relayPauseFirst, relayPauseMax, math.MaxInt64, configureRelay...)
}

func newRelayRigOnFakeClock(t *testing.T, configureRelay ...func(*sessionRelays)) (*relayRig, *clocktest.Fake) {
	t.Helper()
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	for _, configure := range configureRelay {
		configure(rig.relays)
	}
	rig.relays.setOwned(endlessTerm())
	return rig, fake
}

func newRelayRigOnFakeClockWith(t *testing.T, options ...bus.ConnectOption) (*relayRig, *clocktest.Fake) {
	t.Helper()
	rig, fake := newRelayRigUnownedOnFakeClock(t, options...)
	rig.relays.setOwned(endlessTerm())
	return rig, fake
}

func newRelayRigUnownedOnFakeClock(t *testing.T, options ...bus.ConnectOption) (*relayRig, *clocktest.Fake) {
	t.Helper()
	rig := newRelayRigUnownedAsWith(t, relayPauseFirst, relayPauseMax, nil, options...)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	holdRouteBounds(rig.deps)
	return rig, fake
}

func newRelayRigUnowned(t *testing.T, first, max time.Duration, sessionOptions ...session.SessionRegistryOption) *relayRig {
	t.Helper()
	return newRelayRigUnownedAs(t, first, max, nil, sessionOptions...)
}

func newRelayRigUnownedWith(t *testing.T, first, max time.Duration, options ...bus.ConnectOption) *relayRig {
	t.Helper()
	return newRelayRigUnownedAsWith(t, first, max, nil, options...)
}

func newRelayRigUnownedAs(t *testing.T, first, max time.Duration, edge *edgeGrant, sessionOptions ...session.SessionRegistryOption) *relayRig {
	t.Helper()
	url := testnats.URL(t)
	return newRelayRigUnownedOnAs(t, relayRigClient(t, url), url, first, max, edge, sessionOptions...)
}

func newRelayRigUnownedAsWith(t *testing.T, first, max time.Duration, edge *edgeGrant, options ...bus.ConnectOption) *relayRig {
	t.Helper()
	url := testnats.URL(t)
	return newRelayRigUnownedOnAs(t, relayRigClient(t, url, options...), url, first, max, edge)
}

func relayRigClient(t *testing.T, url string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{url}, append([]bus.ConnectOption{bus.WithReplicas(1), answeredRequests(t)}, options...)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func newRelayRigUnownedOn(t *testing.T, client *bus.Client, url string, first, max time.Duration) *relayRig {
	t.Helper()
	return newRelayRigUnownedOnAs(t, client, url, first, max, nil)
}

func newRelayRigUnownedOnAs(t *testing.T, client *bus.Client, url string, first, max time.Duration, edge *edgeGrant, sessionOptions ...session.SessionRegistryOption) *relayRig {
	t.Helper()
	return relayRigOver(t, newSessionConsumerRigOn(t, client, url, sessionOptions...), url, first, max, edge)
}

func relayRigOver(t *testing.T, rig *sessionConsumerRig, url string, first, max time.Duration, edge *edgeGrant) *relayRig {
	t.Helper()
	relay := startUnownedRelayRig(t, rig, url, edge)
	relay.relays.pauseFirst, relay.relays.pauseMax = first, max
	return relay
}

func startUnownedRelayRig(t *testing.T, rig *sessionConsumerRig, url string, edge *edgeGrant) *relayRig {
	t.Helper()
	config := rig.harness.config
	config.edge = edge
	relays, err := startSessionRelays(rig.deps.consumers, config, &bindEvidenceHolder{})
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
	relays.term = endlessTerm()
	return &relayRig{sessionConsumerRig: rig, relays: relays, url: url}
}

func (r *relayRig) serve(known *session.KnownSessions) {
	r.deps.known, r.deps.delivery.known, r.relays.cfg.known = known, known, known
}

func consumerRegistration(sessionID, epoch string, topics ...string) string {
	body, err := json.Marshal(map[string]any{
		"session_id":      sessionID,
		"self_subscribed": true,
		"topics":          append([]string{}, topics...),
		"delivery":        map[string]any{"consumer": true, "epoch": epoch},
	})
	if err != nil {
		panic(err)
	}
	return string(body)
}

func (r *relayRig) storeProjects(t *testing.T, sessionID string, projects ...string) {
	t.Helper()
	entry := r.entry(t, sessionID)
	entry.Projects, entry.BrokerToken = projects, true
	if err := r.deps.sessions.Put(sessionID, entry); err != nil {
		t.Fatalf("store the projects %v of %s: %v", projects, sessionID, err)
	}
}

func (rig *relayRig) storeEvent(t *testing.T, subject string) (contracts.Envelope, uint64) {
	t.Helper()
	item := listenerTestEnvelope(subject, "relay-test-"+id.New())
	ack, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return item, ack.Sequence
}

type relayedFrame struct {
	msg     *natsgo.Msg
	item    contracts.Envelope
	seq     uint64
	arrived time.Time
}

func (f relayedFrame) listener() string {
	session := f.msg.Reply[:strings.LastIndex(f.msg.Reply, ".")]
	return session[:strings.LastIndex(session, ".")]
}

type sessionStandIn struct {
	t          *testing.T
	conn       *natsgo.Conn
	flushes    context.Context
	frames     chan relayedFrame
	silent     atomic.Bool
	closed     atomic.Bool
	probed     atomic.Int32
	probeReply atomic.Pointer[string]
}

func answerDone(relayedFrame) []string { return []string{bus.RelayReplyReceived, bus.RelayReplyDone} }

func startSessionStandIn(t *testing.T, url, sessionID string, answer func(relayedFrame) []string) *sessionStandIn {
	t.Helper()
	return startSessionStandInOn(t, testnats.Connect(t, url), sessionID, answer)
}

func startSessionStandInOn(t *testing.T, conn *natsgo.Conn, sessionID string, answer func(relayedFrame) []string) *sessionStandIn {
	t.Helper()
	flushes, release := clock.WithShownDeadline(testwait.Context(t))
	t.Cleanup(release)
	standIn := &sessionStandIn{t: t, conn: conn, flushes: flushes, frames: make(chan relayedFrame, 256)}
	t.Cleanup(standIn.close)
	if _, err := standIn.conn.Subscribe(bus.DeliverSubject(sessionID), func(msg *natsgo.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			standIn.probeReply.Store(&msg.Reply)
			standIn.probed.Add(1)
			if !standIn.silent.Load() {
				if err := msg.Respond([]byte(bus.RelayReplyDone)); err != nil && !standIn.closedUnder(err) {
					t.Errorf("answer the connection probe of %s: %v", sessionID, err)
				}
			}
			return
		}
		frame := relayedFrame{msg: msg, arrived: time.Now()}
		if err := json.Unmarshal(msg.Data, &frame.item); err != nil {
			t.Errorf("decode a frame for %s: %v", sessionID, err)
			return
		}
		seq, err := strconv.ParseUint(msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
		if err != nil {
			t.Errorf("frame for %s carries stream sequence %q: %v", sessionID, msg.Header.Get(bus.RelayHeaderStreamSeq), err)
		}
		frame.seq = seq
		if !standIn.silent.Load() && answer != nil {
			for _, reply := range answer(frame) {
				standIn.reply(frame, reply)
			}
		}
		standIn.frames <- frame
	}); err != nil {
		t.Fatalf("subscribe the stand-in of %s to its relay subject: %v", sessionID, err)
	}
	if err := standIn.conn.FlushWithContext(standIn.flushes); err != nil {
		t.Fatalf("flush the stand-in's subscription: %v", err)
	}
	return standIn
}

func (s *sessionStandIn) close() {
	s.closed.Store(true)
	s.conn.Close()
}

func (s *sessionStandIn) closeOnceSent(t *testing.T, seq uint64) {
	t.Helper()
	for s.receive(t, 1)[0].seq != seq {
	}
	s.close()
}

func (s *sessionStandIn) closedUnder(err error) bool {
	return s.closed.Load() && (errors.Is(err, natsgo.ErrConnectionClosed) || errors.Is(err, context.Canceled))
}

func (s *sessionStandIn) reply(frame relayedFrame, word string) {
	if err := s.conn.Publish(frame.msg.Reply, []byte(word)); err != nil && !s.closedUnder(err) {
		s.t.Errorf("reply %s to a frame: %v", word, err)
	}
	if err := s.conn.FlushWithContext(s.flushes); err != nil && !s.closedUnder(err) && !testwait.PastGiveUp(s.flushes) {
		s.t.Errorf("flush the reply %s: %v", word, err)
	}
}

func (f relayedFrame) proofSubject() string { return f.msg.Header.Get(relayHeaderFirstHandlingReply) }

func (s *sessionStandIn) replyOn(subject, word string) {
	s.reply(relayedFrame{msg: &natsgo.Msg{Reply: subject}}, word)
}

func (s *sessionStandIn) claim(frame relayedFrame, key string) {
	s.t.Helper()
	subject := frame.proofSubject()
	if subject == "" {
		s.t.Fatal("the Send frame did not carry a stable first-handling reply subject")
	}
	s.replyOn(subject, relayFirstHandlingPrefix+key)
}

func (s *sessionStandIn) collect(t *testing.T, n int, within time.Duration) []relayedFrame {
	t.Helper()
	deadline := time.After(within)
	frames := make([]relayedFrame, 0, n)
	for len(frames) < n {
		select {
		case frame := <-s.frames:
			frames = append(frames, frame)
		case <-deadline:
			t.Fatalf("the session received %d of %d frames within %s: %v", len(frames), n, within, frameEvents(frames))
		}
	}
	return frames
}

func (s *sessionStandIn) none(t *testing.T, window time.Duration) {
	t.Helper()
	select {
	case frame := <-s.frames:
		t.Fatalf("the session received another frame within %s, want none: seq %d event %s", window, frame.seq, frame.item.EventID)
	case <-time.After(window):
	}
}

func (s *sessionStandIn) receive(t *testing.T, n int) []relayedFrame {
	t.Helper()
	frames := make([]relayedFrame, 0, n)
	for len(frames) < n {
		what := fmt.Sprintf("frame %d of %d for the session (received so far: %v)", len(frames)+1, n, frameEvents(frames))
		frames = append(frames, testwait.Receive(t, what, s.frames))
	}
	return frames
}

func (s *sessionStandIn) noneBefore(t *testing.T, marker contracts.Envelope) relayedFrame {
	t.Helper()
	frame := testwait.Receive(t, fmt.Sprintf("marker frame for event %q", marker.EventID), s.frames)
	if frame.item.EventID != marker.EventID {
		t.Fatalf("the session received another frame before marker event %q: seq %d event %q on topic %q", marker.EventID, frame.seq, frame.item.EventID, frame.item.Topic)
	}
	return frame
}

func (rig *relayRig) noneThroughMarker(t *testing.T, standIn *sessionStandIn, sessionID string) relayedFrame {
	t.Helper()
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	return standIn.noneBefore(t, marker)
}

func (s *sessionStandIn) noneThroughPublishedMarker(t *testing.T, publisher *bus.Client, agent, summary string) relayedFrame {
	t.Helper()
	marker := newEnvelope("agent", agent, summary)
	publish(t, publisher, marker)
	return s.noneBefore(t, marker)
}

func frameEvents(frames []relayedFrame) []string {
	events := make([]string, len(frames))
	for i, frame := range frames {
		events[i] = fmt.Sprintf("%d:%s", frame.seq, frame.item.EventID)
	}
	return events
}

func requireFrames(t *testing.T, frames []relayedFrame, want ...contracts.Envelope) {
	t.Helper()
	got := make([]string, len(frames))
	for i, frame := range frames {
		got[i] = frame.item.EventID
		if i > 0 && frame.seq <= frames[i-1].seq {
			t.Fatalf("frames out of stream order: %v", frameEvents(frames))
		}
	}
	wantIDs := make([]string, len(want))
	for i, item := range want {
		wantIDs[i] = item.EventID
	}
	if !slices.Equal(got, wantIDs) {
		t.Fatalf("frames carry %v, want %v", frameEvents(frames), wantIDs)
	}
}

func requireEventuallyDelivered(t *testing.T, s *sessionStandIn, want contracts.Envelope, within time.Duration, allowRedelivered ...contracts.Envelope) relayedFrame {
	t.Helper()
	allowed := map[string]bool{}
	for _, item := range allowRedelivered {
		allowed[item.EventID] = true
	}
	deadline := time.After(within)
	for {
		select {
		case frame := <-s.frames:
			switch {
			case frame.item.EventID == want.EventID:
				return frame
			case allowed[frame.item.EventID]:
				continue
			default:
				t.Fatalf("the session received %s on %s, want the %s frame; only a redelivery of an earlier frame is allowed", frame.item.EventID, frame.item.Topic, want.EventID)
			}
		case <-deadline:
			t.Fatalf("the %s frame did not reach the session within %s", want.EventID, within)
		}
	}
}

func TestSessionConsumerAwaySessionReceivesEachMessageOnceOnReturn(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_away"
	agent := contracts.LegacyAgentSubject(sessionID)
	first := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	before, beforeSeq := rig.storeEvent(t, agent)
	requireFrames(t, first.receive(t, 1), before)
	awaitAcked(t, rig.consumers, sessionID, beforeSeq)

	first.close()
	unanswered := startSessionStandIn(t, rig.url, sessionID, nil)
	var away []contracts.Envelope
	var lastSeq uint64
	for range 3 {
		var item contracts.Envelope
		item, lastSeq = rig.storeEvent(t, agent)
		away = append(away, item)
	}
	unanswered.closeOnceSent(t, lastSeq)
	awaitAckState(t, rig.consumers, sessionID, len(away), beforeSeq)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)

	second := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	requireFrames(t, second.receive(t, 3), away...)
	rig.noneThroughMarker(t, second, sessionID)
}

func TestASessionRelayRestartsAtTheAckFloorWhenItsConsumerConnectionReconnects(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	consumerRig := newSessionConsumerRigWithConnections(t, client, url, proxy.URL(), nil, []bus.ConnectOption{bus.WithPromptReconnect()})
	const sessionID = "ses_pull_reconnect"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, nil)
	consumerRig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	rig := startUnownedRelayRig(t, consumerRig, url, nil)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	rig.relays.setOwned(endlessTerm())

	before, floor := rig.storeEvent(t, agent)
	first := standIn.receive(t, 1)
	requireFrames(t, first, before)
	standIn.reply(first[0], bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, floor)

	const pullLost = "session relay lost its NATS connection to pull the session's consumer; it restarts at the ack floor once the connection is back"
	for attempt := 1; attempt <= 2; attempt++ {
		held, _ := rig.storeEvent(t, agent)
		pending := standIn.receive(t, 1)
		requireFrames(t, pending, held)
		standIn.reply(pending[0], bus.RelayReplyReceived)
		awaitAckState(t, rig.consumers, sessionID, 1, floor)
		awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
		awaitPulled(t, rig.consumers, []string{sessionID})

		proxy.Cut()
		proxy.Restore()
		testwait.Until(t, fmt.Sprintf("the relay to log after reconnect %d: %s", attempt, pullLost), func() (int, bool) {
			lost := len(linesIn(rig.harness.logs.String(), pullLost, map[string]any{"session_id": sessionID}))
			return lost, lost == attempt
		})

		after, seq := rig.storeEvent(t, agent)
		for _, want := range []contracts.Envelope{held, after} {
			frames := standIn.receive(t, 1)
			requireFrames(t, frames, want)
			standIn.reply(frames[0], bus.RelayReplyDone)
		}
		awaitAcked(t, rig.consumers, sessionID, seq)
		floor = seq
	}
}

func TestSessionConsumerAcksAFrameOnlyOnDone(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigOnFakeClock(t)
	const sessionID = "ses_ack_on_done"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))

	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, stored)
	header := frame.msg.Header
	if got := header.Get(bus.RelayHeaderSubject); got != contracts.LegacyAgentSubject(sessionID) {
		t.Errorf("%s = %q, want the stored subject", bus.RelayHeaderSubject, got)
	}
	if got := header.Get(bus.RelayHeaderStreamID); got != rig.streamID(t) {
		t.Errorf("%s = %q, want the stream's identity %q", bus.RelayHeaderStreamID, got, rig.streamID(t))
	}
	if got := header.Get(bus.RelayHeaderDelivered); got != "1" {
		t.Errorf("%s = %q, want 1", bus.RelayHeaderDelivered, got)
	}
	raw, err := rig.harness.client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the stored message at seq %d: %v", seq, err)
	}
	storedAt, err := time.Parse(time.RFC3339Nano, header.Get(bus.RelayHeaderStoredAt))
	if err != nil || !strings.HasSuffix(header.Get(bus.RelayHeaderStoredAt), "Z") || !storedAt.Equal(raw.Time) {
		t.Errorf("%s = %q, want the stream's stored time %s in RFC 3339 with nanoseconds, UTC: %v",
			bus.RelayHeaderStoredAt, header.Get(bus.RelayHeaderStoredAt), raw.Time.UTC().Format(time.RFC3339Nano), err)
	}
	if got := header.Get(bus.RelayHeaderGap); got != "" {
		t.Errorf("%s = %q on a restart that lost nothing", bus.RelayHeaderGap, got)
	}

	awaitAckState(t, rig.consumers, sessionID, 1, 0)
	standIn.reply(frame, bus.RelayReplyReceived)
	testwait.Eventually(t, "the relay to process the first frame's received reply", func() bool {
		var answered bool
		withHeldRelayFrame(t, rig, frame, func(held *relayFrame) { answered = held.answered })
		return answered
	})
	markerFrame := rig.noneThroughMarker(t, standIn, sessionID)
	fake.AwaitArmedAt(t, "the marker's receipt deadline", fake.Now().Add(relayReceiptWait))
	readConsumer := func() *jetstream.ConsumerInfo {
		info, err := rig.consumers.Info(context.Background(), sessionID)
		if err != nil {
			t.Fatalf("read the consumer: %v", err)
		}
		return info
	}
	testwait.Until(t, "the consumer to hold both frames pending", func() (int, bool) {
		info := readConsumer()
		if info.AckFloor.Stream >= seq {
			t.Fatalf("after received alone the ack floor reached %d; want the first frame (seq %d) pending", info.AckFloor.Stream, seq)
		}
		return info.NumAckPending, info.NumAckPending == 2
	})
	standIn.reply(markerFrame, bus.RelayReplyDone)
	info := testwait.Until(t, "the consumer to process the marker's done", func() (*jetstream.ConsumerInfo, bool) {
		info := readConsumer()
		return info, info.NumAckPending <= 1
	})
	if info.NumAckPending != 1 || info.AckFloor.Stream >= seq {
		t.Fatalf("after received alone the consumer has %d pending ack, ack floor %d; want the message (seq %d) pending", info.NumAckPending, info.AckFloor.Stream, seq)
	}

	standIn.reply(frame, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, markerFrame.seq)
}

func (rig *relayRig) awaitFrameAnswered(t *testing.T, standIn *sessionStandIn, want contracts.Envelope) {
	t.Helper()
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, want)
	testwait.Eventually(t, "the relay to take the session's answer to its frame", func() bool {
		var answered bool
		withHeldRelayFrame(t, rig, frames[0], func(held *relayFrame) { answered = held.answered })
		return answered
	})
}

func leavePullWaiting(t *testing.T, conn *natsgo.Conn, sessionID string) {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no consumer name for %s", sessionID)
	}
	inbox := conn.NewInbox()
	sub, err := conn.Subscribe(inbox, func(*natsgo.Msg) {})
	if err != nil {
		t.Fatalf("subscribe the inbox of a pull that waits on the consumer of %s: %v", sessionID, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+name, inbox, []byte(`{"batch":1024,"expires":30000000000}`)); err != nil {
		t.Fatalf("send a pull request that waits on the consumer of %s: %v", sessionID, err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testwait.Until(t, "a pull request to wait on the consumer of "+sessionID+", so that a restart with an unconfirmed message makes the consumer again", func() (string, bool) {
		info, err := js.ConsumerInfo(bus.Stream, name)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("NumWaiting %d", info.NumWaiting), info.NumWaiting > 0
	})
}

func awaitAcked(t *testing.T, consumers *bus.SessionConsumers, sessionID string, seq uint64) {
	t.Helper()
	awaitAckState(t, consumers, sessionID, 0, seq)
}

func awaitAckState(t *testing.T, consumers *bus.SessionConsumers, sessionID string, pending int, floor uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the consumer of %s to hold %d pending ack with everything through %d acked", sessionID, pending, floor), func() (string, bool) {
		ctx := testwait.Context(t)
		info, err := consumers.Info(ctx, sessionID)
		if errors.Is(err, bus.ErrSessionConsumerNotFound) {
			return "no consumer yet", false
		}
		if err != nil {
			if testwait.PastGiveUp(ctx) {
				return "the read of the consumer had no answer by the give-up: " + err.Error(), false
			}
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		return fmt.Sprintf("%d pending ack, ack floor %d", info.NumAckPending, info.AckFloor.Stream), info.NumAckPending == pending && info.AckFloor.Stream >= floor
	})
}

func requireSettledBefore(t *testing.T, consumers *bus.SessionConsumers, sessionID string, seq, fenceSeq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	info := testwait.Until(t, fmt.Sprintf("the consumer of %s to hold at most one message for an acknowledgement, as it does once it processed the done of the frame of %d", sessionID, fenceSeq), func() (*jetstream.ConsumerInfo, bool) {
		info, err := consumers.Info(ctx, sessionID)
		if errors.Is(err, bus.ErrSessionConsumerNotFound) {
			return nil, false
		}
		if err != nil {
			if testwait.PastGiveUp(ctx) {
				return nil, false
			}
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		return info, info.NumAckPending <= 1
	})
	if info.AckFloor.Stream < seq {
		t.Fatalf("the answer to the frame of %d settled nothing: once the consumer of %s processed the done of the frame after it (%d), %d messages await an acknowledgement and the ack floor is %d, want everything through %d acknowledged",
			seq, sessionID, fenceSeq, info.NumAckPending, info.AckFloor.Stream, seq)
	}
	awaitAcked(t, consumers, sessionID, fenceSeq)
}

func requireUnsettledBefore(t *testing.T, consumers *bus.SessionConsumers, sessionID string, seq, fenceSeq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	info := testwait.Until(t, fmt.Sprintf("the consumer of %s to hold at most one message for an acknowledgement, as it does once it processed the done of the frame of %d", sessionID, fenceSeq), func() (*jetstream.ConsumerInfo, bool) {
		info, err := consumers.Info(ctx, sessionID)
		if errors.Is(err, bus.ErrSessionConsumerNotFound) {
			return nil, false
		}
		if err != nil {
			if testwait.PastGiveUp(ctx) {
				return nil, false
			}
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		return info, info.NumAckPending <= 1
	})
	if info.AckFloor.Stream >= seq {
		t.Fatalf("the relay acknowledged the message of %d before the session answered its frame anything that settles it: once the consumer of %s processed the done of the frame after it (%d), %d messages await an acknowledgement and the ack floor is %d, want the message of %d still awaiting one",
			seq, sessionID, fenceSeq, info.NumAckPending, info.AckFloor.Stream, seq)
	}
}

func (rig *relayRig) requireSettledBeforeFence(t *testing.T, standIn *sessionStandIn, sessionID string, seq uint64) {
	t.Helper()
	fence, fenceSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, fence)
	standIn.reply(frame, bus.RelayReplyReceived)
	standIn.reply(frame, bus.RelayReplyDone)
	requireSettledBefore(t, rig.consumers, sessionID, seq, fenceSeq)
}

func TestSessionConsumerHeldFrameDoesNotDelayLaterReceiptsAndSurvivesARestart(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	const sessionID = "ses_held"
	agent := contracts.LegacyAgentSubject(sessionID)
	var ledgerMu sync.Mutex
	var shown []string
	ledger := map[string]bool{}
	held := ""
	show := func(frame relayedFrame) []string {
		ledgerMu.Lock()
		defer ledgerMu.Unlock()
		if frame.item.EventID == held {
			return []string{bus.RelayReplyReceived, bus.RelayReplyProgress}
		}
		if !ledger[frame.item.EventID] {
			ledger[frame.item.EventID] = true
			shown = append(shown, frame.item.EventID)
		}
		return []string{bus.RelayReplyReceived, bus.RelayReplyDone}
	}
	first := startSessionStandIn(t, rig.url, sessionID, show)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	e0, e0Seq := rig.storeEvent(t, agent)
	requireFrames(t, first.receive(t, 1), e0)

	e1 := listenerTestEnvelope(agent, "relay-test-held")
	ledgerMu.Lock()
	held = e1.EventID
	ledgerMu.Unlock()
	if _, err := rig.harness.client.JS().Publish(agent, marshalListenerEnvelope(t, e1)); err != nil {
		t.Fatalf("store the held message: %v", err)
	}
	e2, _ := rig.storeEvent(t, agent)
	e3, _ := rig.storeEvent(t, agent)
	requireFrames(t, first.receive(t, 3), e1, e2, e3)
	awaitAckState(t, rig.consumers, sessionID, 1, e0Seq)

	first.close()
	ledgerMu.Lock()
	held = ""
	ledgerMu.Unlock()
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	second := startSessionStandIn(t, rig.url, sessionID, show)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	requireFrames(t, second.receive(t, 1), e1)

	ledgerMu.Lock()
	got := slices.Clone(shown)
	ledgerMu.Unlock()
	want := []string{e0.EventID, e2.EventID, e3.EventID, e1.EventID}
	if !slices.Equal(got, want) {
		t.Fatalf("the session showed %v, want each event once: %v", got, want)
	}
	rig.noneThroughMarker(t, second, sessionID)
}

func TestSessionConsumerNewEpochHeardAfterTheRunRestartedRestartsNothing(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	const sessionID = "ses_epoch_heard_late"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, func(relayedFrame) []string { return []string{bus.RelayReplyReceived} })
	heard := rig.deps.consumers.mark()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	held, _ := rig.storeEvent(t, agent)
	first := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{first}, held)
	var run *relayRun
	withHeldRelayFrame(t, rig, first, func(held *relayFrame) { run = held.run })
	barrier := rig.deps.consumers.mark()
	rig.relays.registered(sessionID, false, barrier, relayConsumerFloor{})
	awaitRelayWake(t, run, barrier)

	rig.relays.registered(sessionID, true, heard, relayConsumerFloor{})
	awaitRelayWake(t, run, heard)
	marker := rig.noneThroughMarker(t, standIn, sessionID)

	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	frames := standIn.receive(t, 2)
	requireFrames(t, frames, held, marker.item)
	for _, frame := range frames {
		standIn.reply(frame, bus.RelayReplyDone)
	}
	awaitAcked(t, rig.consumers, sessionID, marker.seq)
	rig.noneThroughMarker(t, standIn, sessionID)
}

func awaitRelayWake(t *testing.T, run *relayRun, mark uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the original run to receive wake %d", mark), func() (string, bool) {
		select {
		case <-run.done:
			t.Fatal("the relay replaced the original run instead of waking it")
		case got := <-run.resume:
			return fmt.Sprintf("wake %d", got), got == mark
		default:
		}
		return "no wake pending", false
	})
}

func TestSessionConsumerRestartWritesTheTopicsStoredWhenItHoldsTheLock(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_restart_stale"
	const followed = "notifications.dispatch.issue.RESTARTSTALE.>"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	before, beforeSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), before)
	awaitAcked(t, rig.consumers, sessionID, beforeSeq)

	unlock := rig.deps.consumers.locks.lock(sessionID)
	rig.relays.registered(sessionID, true, rig.deps.consumers.mark(), relayConsumerFloor{})
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 2)
	followWhileLocked(t, rig.sessionConsumerRig, sessionID, followed)
	unlock()
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 0)

	item, _ := rig.storeEvent(t, "notifications.dispatch.issue.RESTARTSTALE.comment")
	requireFrames(t, standIn.receive(t, 1), item)
	requireFilters(t, rig.sessionConsumerRig, sessionID, followed)
}

func filterOnLists(t *testing.T, rig *sessionConsumerRig, sessionID string, lists ...string) {
	t.Helper()
	if err := rig.consumers.UpdateFilter(testwait.Context(t), sessionID, bus.SessionConsumerFilters(bus.SessionOwnSubjects(sessionID), lists)); err != nil {
		t.Fatalf("filter the consumer of %s on the lists, as an earlier listener did: %v", sessionID, err)
	}
}

// TestARelayWithholdsAListThatWaitsForItsConfirmation holds a session whose consumer an earlier listener
// filtered on two lists, its own among them, and which took both and confirmed neither. A registration
// puts the filter right. The relay's start keeps the consumer and has the server send both lists again,
// whatever the filter says by then.
func TestARelayWithholdsAListThatWaitsForItsConfirmation(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	addStreamSubject(t, rig.harness.client.JS(), native.SessionListPrefix+">")
	const sessionID = "ses_list_unconfirmed"
	lists := []string{native.SessionListPrefix + sessionID, native.SessionListPrefix + "ses_list_unconfirmed_other"}
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	filterOnLists(t, rig.sessionConsumerRig, sessionID, lists...)
	ctx := testwait.Context(t)
	pull, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID), nil)
	if err != nil {
		t.Fatalf("pull the consumer of %s: %v", sessionID, err)
	}
	var last uint64
	for _, list := range lists {
		_, last = rig.storeEvent(t, list)
		if msg, err := pull.Next(ctx); err != nil || msg.Subject != list {
			t.Fatalf("the consumer of %s delivered %q, %v; want the list on %s", sessionID, msg.Subject, err, list)
		}
	}
	pull.Stop()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	requireFilters(t, rig.sessionConsumerRig, sessionID)
	awaitAckState(t, rig.consumers, sessionID, len(lists), 0)

	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.relays.setOwned(endlessTerm())

	rig.noneThroughMarker(t, standIn, sessionID)
	awaitAckState(t, rig.consumers, sessionID, 0, last)
}

func TestARelayRestartLeavesOutAFollowOfAListThatAnEarlierListenerStored(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	addStreamSubject(t, rig.harness.client.JS(), native.SessionListPrefix+">")
	const sessionID = "ses_restart_list"
	const followed = "notifications.dispatch.issue.RESTARTLIST.>"
	lists := []string{native.SessionListPrefix + sessionID, native.SessionListPrefix + "ses_restart_list_other"}
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	before, beforeSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), before)
	awaitAcked(t, rig.consumers, sessionID, beforeSeq)

	unlock := rig.deps.consumers.locks.lock(sessionID)
	rig.relays.registered(sessionID, true, rig.deps.consumers.mark(), relayConsumerFloor{})
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 2)
	filterOnLists(t, rig.sessionConsumerRig, sessionID, lists...)
	storeRawRow(t, rig.harness.registry, rig.harness.client, sessionID, append(lists, followed)...)
	unlock()
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 0)

	for _, list := range lists {
		rig.storeEvent(t, list)
	}
	item, _ := rig.storeEvent(t, "notifications.dispatch.issue.RESTARTLIST.comment")
	requireFrames(t, standIn.receive(t, 1), item)
	requireFilters(t, rig.sessionConsumerRig, sessionID, followed)
}

func TestRelayRunExitTakesOrRefusesEveryWake(t *testing.T) {
	t.Parallel()
	wokenFirst := &relayRun{resume: make(chan uint64, 1)}
	if !wokenFirst.wake(7) {
		t.Fatal("a run that is not returning refused a wake")
	}
	if heard, woken := wokenFirst.exit(); !woken || heard != 7 {
		t.Fatalf("the run's exit took a wake %t of mark %d, want the wake sent before it, of mark 7", woken, heard)
	}

	exitedFirst := &relayRun{resume: make(chan uint64, 1)}
	if _, woken := exitedFirst.exit(); woken {
		t.Fatal("the run's exit found a wake nobody sent")
	}
	if exitedFirst.wake(7) {
		t.Fatal("a returning run took a wake, which nothing would act on")
	}
}

func TestRelayRunRetryWaitEndsOnAWake(t *testing.T) {
	t.Parallel()
	run := &relayRun{resume: make(chan uint64, 1)}
	run.wake(1)
	fake := clocktest.New(time.Unix(0, 0))
	goesOn := make(chan bool, 1)
	go func() { goesOn <- run.waitRetry(t.Context(), fake, relayRetryFirst) }()
	if !testwait.Receive(t, "the retry wait to end on the wake sent before it", goesOn) {
		t.Fatal("the retry wait reported the run stopped")
	}
}

func newRestartableRun(t *testing.T, prefix string) (*relayRig, *relayRun) {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := prefix + id.New()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	return rig, &relayRun{sessionID: sessionID, resume: make(chan uint64, 1)}
}

func (rig *relayRig) restartRun(t *testing.T, run *relayRun) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, pull, outcome := rig.relays.restart(ctx, run)
	if pull == nil {
		t.Fatalf("the restart started no pull (outcome %d):\n%s", outcome, rig.harness.logs.String())
	}
	pull.Stop()
}

// If this test fails because it is brittle, delete it.
func TestRelayRunWakeFromBeforeARestartCostsNoRetryStep(t *testing.T) {
	t.Parallel()
	rig, run := newRestartableRun(t, "ses_wake_before_restart_")
	if !run.wake(rig.relays.delivery.mark()) {
		t.Fatal("a run that is not returning refused a wake")
	}
	rig.restartRun(t, run)
	const backoff = 300 * time.Millisecond
	started := time.Now()
	if !run.waitRetry(context.Background(), clock.Real(), backoff) {
		t.Fatal("the retry wait reported the run stopped")
	}
	if waited := time.Since(started); waited < backoff {
		t.Fatalf("the retry wait after a restart that started its pull ended after %s, want its whole %s backoff: the wake sent before that restart cut it short", waited.Round(time.Millisecond), backoff)
	}
}

func TestRelayRunWakeAfterARestartEndsTheRetryWaitAtOnce(t *testing.T) {
	t.Parallel()
	rig, run := newRestartableRun(t, "ses_wake_after_restart_")
	rig.restartRun(t, run)
	if !run.wake(rig.relays.delivery.mark()) {
		t.Fatal("a run that is not returning refused a wake")
	}
	goesOn := make(chan bool, 1)
	go func() { goesOn <- run.waitRetry(context.Background(), clock.Real(), time.Hour) }()
	select {
	case ok := <-goesOn:
		if !ok {
			t.Fatal("the retry wait reported the run stopped")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the retry wait did not end on the wake sent after the restart that started the run's pull")
	}
}

// If this test fails because it is brittle, delete it.
func TestRelayRunWakeHeardLateForARegistrationItsRestartReadCostsNoRetryStep(t *testing.T) {
	t.Parallel()
	rig, run := newRestartableRun(t, "ses_wake_heard_late_")
	heard := rig.relays.delivery.mark()
	rig.restartRun(t, run)
	if !run.wake(heard) {
		t.Fatal("a run that is not returning refused a wake")
	}
	const backoff = 300 * time.Millisecond
	started := time.Now()
	if !run.waitRetry(context.Background(), clock.Real(), backoff) {
		t.Fatal("the retry wait reported the run stopped")
	}
	if waited := time.Since(started); waited < backoff {
		t.Fatalf("the retry wait ended after %s, want its whole %s backoff: the wake of a registration (mark %d) the restart read (mark %d) cut it short", waited.Round(time.Millisecond), backoff, heard, run.restartedAt.Load())
	}
}

func TestRelayRunExitReportsOnlyAWakeItsRestartDidNotRead(t *testing.T) {
	t.Parallel()
	rig, read := newRestartableRun(t, "ses_exit_wake_read_")
	heard := rig.relays.delivery.mark()
	rig.restartRun(t, read)
	if !read.wake(heard) {
		t.Fatal("a run that is not returning refused a wake")
	}
	if got, woken := read.exit(); woken {
		t.Fatalf("the run's exit reported the wake of mark %d, of a registration its restart (mark %d) read", got, read.restartedAt.Load())
	}

	unread := &relayRun{sessionID: read.sessionID, resume: make(chan uint64, 1)}
	rig.restartRun(t, unread)
	after := rig.relays.delivery.mark()
	if !unread.wake(after) {
		t.Fatal("a run that is not returning refused a wake")
	}
	if got, woken := unread.exit(); !woken || got != after {
		t.Fatalf("the run's exit reported a wake %t of mark %d, want the wake of mark %d, of a registration after its restart (mark %d)", woken, got, after, unread.restartedAt.Load())
	}
}

func TestARestartWhoseSettleOutlivesItsCallBudgetStillPulls(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hub := testnats.StartProxy(t, url)
	rig := newRelayRigUnownedOn(t, relayRigClient(t, hub.URL()), url, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	sessionID := "ses_restart_settle_budget_" + id.New()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	rowReads := "$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + ".$KV." + bus.InterestBucket + "." + sessionID
	withheld := make(chan *testnats.Withheld, 1)
	var once sync.Once
	rig.deps.consumers.consumers.SetInfoFault(func(string) error {
		once.Do(func() { withheld <- hub.Withhold(rowReads, "") })
		return nil
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })

	type restarted struct {
		pull    *bus.SessionPull
		outcome relayOutcome
	}
	done := make(chan restarted, 1)
	run := &relayRun{sessionID: sessionID, resume: make(chan uint64, 1)}
	ctx := testwait.Context(t)
	go func() {
		_, pull, outcome := rig.relays.restart(ctx, run)
		if pull != nil || !testwait.PastGiveUp(ctx) {
			done <- restarted{pull: pull, outcome: outcome}
		}
	}()
	settle := testwait.Receive(t, "the restart's consumer read of "+sessionID, withheld)
	defer settle.Release()
	testwait.Receive(t, "the proxy to withhold the restart's settle read of the interest row of "+sessionID, settle.Held())
	fake.Advance(relayRestartCallBudget())
	got := testwait.Receive(t, "the restart of "+sessionID+" to return", done)
	if got.pull == nil {
		t.Fatalf("the restart whose settle read outlived its %s call budget started no pull (outcome %d), want it to pull the consumer it kept:\n%s", relayRestartCallBudget(), got.outcome, rig.harness.logs.String())
	}
	got.pull.Stop()
	if lines := linesIn(rig.harness.logs.String(), fenceReadFailureLine, map[string]any{"session_id": sessionID}); len(lines) != 1 {
		t.Fatalf("the listener logged %d lines of a settle left unjudged for %s, want 1: the budget did not end the settle's read, so the row tested nothing:\n%s", len(lines), sessionID, rig.harness.logs.String())
	}
}

// A restart whose settle reads the session's interest row as missing after the restart's write -
// deleted, or a newer row this build cannot decode - and then cannot read that row from the
// leaders, starts no pull and logs no line of a newer row: nothing judged the row, so the filter
// the restart wrote may be an older row's than one the bucket lost, and the relay retries. Pulling,
// the restart moved the consumer past every message of a topic only the lost row named. The
// boundary is the settle's sight of a missing row: a settle whose own read fails, having seen
// nothing, still pulls (TestARestartWhoseSettleOutlivesItsCallBudgetStillPulls).
//
// The listener's main connection goes through a proxy. At the restart's consumer read
// (SetInfoFault), which comes after its read of the session's stored topics, the row loses the
// session's row and has the proxy withhold the leader reads of it. The settle's own read after the
// write is a direct get, which reads a value that is no row of the session again from the leader
// (store.Registry.RefreshAt, bus.KeyValue.ReadStored). The undecodable case lets that read through,
// so the next leader read is the judgement of the missing row; the unread case withholds that
// read itself, after the direct get met the value it refused (store.ErrInterestRefusedUnread). Once
// a leader read is held, the row moves the relay's clock to the end of the restart's call budget,
// which ends the read.
func TestARestartWhoseSettleCannotJudgeTheRowItFoundGoneStartsNoPull(t *testing.T) {
	t.Parallel()
	undecodable := func(kv natsgo.KeyValue, sessionID string) error {
		_, err := kv.Put(sessionID, []byte("{no interest row"))
		return err
	}
	for _, loss := range []struct {
		name string
		lose func(kv natsgo.KeyValue, sessionID string) error
		own  int
	}{
		{"deleted", func(kv natsgo.KeyValue, sessionID string) error { return kv.Delete(sessionID) }, 0},
		{"undecodable", undecodable, 1},
		{"undecodable_unread", undecodable, 0},
	} {
		t.Run(loss.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			hub := testnats.StartProxy(t, url)
			rig := newRelayRigUnownedOn(t, relayRigClient(t, hub.URL()), url, relayPauseFirst, relayPauseMax)
			fake := clocktest.New(time.Unix(0, 0))
			rig.relays.clock = fake
			sessionID := "ses_restart_settle_unjudged_" + loss.name + "_" + id.New()
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", "notifications.team.settleunjudged.all"))

			leaderReads := "$JS.API.STREAM.MSG.GET.KV_" + bus.InterestBucket
			withheld := make(chan *testnats.Withheld, 1)
			var once sync.Once
			rig.deps.consumers.consumers.SetInfoFault(func(string) error {
				once.Do(func() {
					if err := loss.lose(interestBucket(t, rig.sessionConsumerRig), sessionID); err != nil {
						t.Errorf("lose %s's interest row under the restart: %v", sessionID, err)
					}
					withheld <- hub.Withhold(leaderReads, sessionID)
				})
				return nil
			})
			t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })

			type restarted struct {
				pull    *bus.SessionPull
				outcome relayOutcome
			}
			done := make(chan restarted, 1)
			run := &relayRun{sessionID: sessionID, resume: make(chan uint64, 1)}
			ctx := testwait.Context(t)
			go func() {
				_, pull, outcome := rig.relays.restart(ctx, run)
				done <- restarted{pull: pull, outcome: outcome}
			}()
			judged := testwait.Receive(t, "the restart's consumer read of "+sessionID, withheld)
			defer func() { judged.Release() }()
			for range loss.own {
				testwait.Receive(t, "the proxy to withhold the settle's own leader read of the interest row of "+sessionID, judged.Held())
				next := hub.Withhold(leaderReads, sessionID)
				judged.Release()
				judged = next
			}
			testwait.Receive(t, "the proxy to withhold the judgement's leader read of the interest row of "+sessionID, judged.Held())
			fake.Advance(relayRestartCallBudget())
			got := testwait.Receive(t, "the restart of "+sessionID+" to return", done)
			logs := rig.harness.logs.String()
			if got.pull != nil {
				got.pull.Stop()
				t.Fatalf("the restart whose settle found the row %s and could not read it from the leaders started a pull (outcome %d), want none:\n%s", loss.name, got.outcome, logs)
			}
			if got.outcome != relayRetry {
				t.Errorf("the restart whose settle found the row %s and could not read it from the leaders returned outcome %d, want relayRetry (%d)", loss.name, got.outcome, relayRetry)
			}
			if lines := linesIn(logs, fenceReadFailureLine, map[string]any{"session_id": sessionID}); len(lines) != 1 {
				t.Fatalf("the listener logged %d lines of a settle left unjudged for %s, want 1: the budget did not end the leader read, so the row tested nothing:\n%s", len(lines), sessionID, logs)
			}
			if lines := linesIn(logs, fenceExhaustionLine, map[string]any{"session_id": sessionID}); len(lines) != 0 {
				t.Errorf("the listener logged a filter left on an older interest row for %s, whose bucket holds no row it can read:\n%s", sessionID, logs)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestRelayRunPauseOutlastsAWakeHeardBeforeItsFrame(t *testing.T) {
	t.Parallel()
	const from = 5
	run := &relayRun{resume: make(chan uint64, 1)}
	if !run.wake(from) {
		t.Fatal("a run that is not returning refused a wake")
	}
	const pause = 300 * time.Millisecond
	started := time.Now()
	if goesOn, woken := run.waitPause(context.Background(), clock.Real(), pause, from); !goesOn || woken {
		t.Fatalf("the pause reported goesOn %t, woken %t, want the run going on, its backoff waited out", goesOn, woken)
	}
	if waited := time.Since(started); waited < pause {
		t.Fatalf("the pause ended after %s, want its whole %s: the wake sent before it began cut it short", waited.Round(time.Millisecond), pause)
	}

	if !run.wake(from) {
		t.Fatal("a run that is not returning refused a wake")
	}
	goesOn := make(chan bool, 1)
	go func() {
		ok, _ := run.waitPause(context.Background(), clock.Real(), time.Hour, from)
		goesOn <- ok
	}()
	select {
	case <-goesOn:
		t.Fatalf("an hour-long pause ended within %s on the wake sent before it began", pause)
	case <-time.After(pause):
	}
	ended := time.After(5 * time.Second)
	for {
		run.wake(from + 1)
		select {
		case ok := <-goesOn:
			if !ok {
				t.Fatal("the pause reported the run stopped")
			}
			return
		case <-ended:
			t.Fatal("the pause did not end on the wakes sent during it")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestASilentSessionThatLeftATopicIsNotSentAllItsMessagesAgainAtEachPause(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			if mode == consumernames.ModeFresh {
				admin := testnats.Connect(t, url)
				if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
					t.Fatalf("create the selection bucket: %v", err)
				}
			}
			named := bus.WithConsumerNames(mode)
			rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url, named), url, url, []bus.ConnectOption{named}, nil), url, relayPauseFirst, relayPauseMax, nil)
			fake := clocktest.New(time.Unix(0, 0))
			rig.relays.clock = fake
			const sessionID, topic = "ses_left_while_silent", "notifications.dispatch.issue.LEFT.comment"
			agent := contracts.LegacyAgentSubject(sessionID)
			standIn := startSessionStandIn(t, url, sessionID, nil)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
			left, _ := rig.storeEvent(t, topic)
			first, _ := rig.storeEvent(t, agent)
			second, _ := rig.storeEvent(t, agent)
			leaveUnconfirmed(t, rig.consumers, sessionID, 3)
			rig.relays.setOwned(endlessTerm())
			requireFrames(t, standIn.receive(t, 3), left, first, second)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
			rig.post(t, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["`+topic+`"]}`)

			pause := relayPauseFirst
			for range 3 {
				ends := expireReceiptWaitIntoPause(t, fake, pause)
				fake.Set(ends)
				pause = min(2*pause, relayPauseMax)
				requireFrames(t, standIn.receive(t, 1), first)
			}
			requireRewinds(t, rig, sessionID, relayRewindFilterChanged.String())
		})
	}
}

func TestSessionConsumerUnreachableSessionPausesAndSendsAgainAfterItsBackoff(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigOnFakeClock(t)
	const sessionID = "ses_unreachable"
	standIn, e1, e2, deadline := pauseSessionRelay(t, rig, fake, sessionID)

	fake.Set(deadline.Add(-time.Nanosecond))
	requireRelayStillPaused(t, fake, deadline, standIn)
	standIn.silent.Store(false)
	fake.Set(deadline)
	probe := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{probe}, e1)
	next := standIn.receive(t, 1)[0]
	if next.item.EventID == e1.EventID {
		next = standIn.receive(t, 1)[0]
	}
	requireFrames(t, []relayedFrame{probe, next}, e1, e2)
	rig.noneThroughMarker(t, standIn, sessionID)
	requireOnePause(t, rig, sessionID)
	for _, resume := range []string{bus.RelayReplyReceived, bus.RelayReplyDone, "registration"} {
		t.Run(resume+" with an unseen prefetched message", func(t *testing.T) {
			t.Parallel()
			testPausedRelayProbeRewinds(t, resume)
		})
	}
	for _, change := range []string{"removed", "stream identity", "admission", "consumer removed", "consumer replaced"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			testPausedRelayProbeRevalidates(t, change)
		})
	}
	t.Run("stale done after stream replacement", func(t *testing.T) {
		t.Parallel()
		testPausedProbeStaleDoneAfterStreamReplacement(t)
	})
	t.Run("direct Send becomes one user turn after a minute", func(t *testing.T) {
		t.Parallel()
		testDelayedDirectSend(t, false)
	})
	t.Run("direct Send becomes one user turn after the edge withholds its first copy", func(t *testing.T) {
		t.Parallel()
		testDelayedDirectSend(t, true)
	})
}

func testDelayedDirectSend(t *testing.T, withholdFirstCopy bool) {
	t.Helper()
	const sessionID = dispatchRequestTarget
	const send = "a direct Send"
	relay, fake := newRelayRigUnownedOnFakeClock(t, eventPublisherBounds(t)...)
	if withholdFirstCopy {
		relay.relays.nakDelay = 20 * time.Millisecond
	}
	routes, token := listenerForDispatch(t, relay.deps, relay.mux)
	var sent listenerwire.SendRequest
	if err := json.Unmarshal([]byte(loadDispatchFrames(t).Requests[send].Body), &sent); err != nil || sent.DirectSend == nil {
		t.Fatalf("%s's %q names no direct Send (%v)", dispatchFramesFile, send, err)
	}
	messageID := sent.DirectSend.MessageID

	standIn := startSessionStandIn(t, relay.url, sessionID, nil)
	relay.register(t, sessionID, deliveryModes(map[string]any{
		"delivery": map[string]any{"consumer": true, "epoch": "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"},
	}))
	relay.relays.setOwned(endlessTerm())
	blocker, _ := relay.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), blocker)
	awaitSessionConsumerStored(t, relay.harness.client.Conn, sessionID)
	backoff := relayPauseFirst
	resume := expireReceiptWaitIntoPause(t, fake, backoff)
	sentAt := fake.Now()

	read := httptest.NewRecorder()
	routes.ServeHTTP(read, dispatchsRequest(t, "a delivery's read of a session by its id", sessionID, "", "", "Bearer "+token))
	var found listenerwire.SessionInfo
	if err := json.Unmarshal(read.Body.Bytes(), &found); err != nil || read.Code != http.StatusOK || found.SessionID != sessionID ||
		found.State != session.Live || !slices.Equal(found.Capabilities, dispatchModes) {
		t.Fatalf("Dispatch's read of the session whose relay is paused: status=%d body=%s (%v), want 200 naming it live, with the modes %v", read.Code, read.Body.String(), err, dispatchModes)
	}
	stored := httptest.NewRecorder()
	routes.ServeHTTP(stored, dispatchsRequest(t, send, sessionID, "", "", "Bearer "+token))
	if stored.Code != http.StatusOK {
		t.Fatalf("store the Send: status=%d body=%s", stored.Code, stored.Body.String())
	}
	var answer listenerwire.SendResponse
	if err := json.Unmarshal(stored.Body.Bytes(), &answer); err != nil || answer.EventID == "" ||
		answer.Recipient != sessionID || answer.State != sessionStateConnected {
		t.Fatalf("the listener stored the Send with %s, want its envelope id and the session, whose relay is paused, connected (%v)", stored.Body.String(), err)
	}
	envelopeID := answer.EventID
	if standIn.probed.Load() == 0 {
		t.Fatal("the listener never checked the target session's connection")
	}

	for resume.Sub(sentAt) <= time.Minute {
		requireRelayStillPaused(t, fake, resume, standIn)
		fake.Set(resume)
		requireFrames(t, standIn.receive(t, 1), blocker)
		expireReceiptWait(t, fake)
		backoff = min(backoff*2, relayPauseMax)
		resume = fake.Now().Add(backoff)
		fake.AwaitArmedAt(t, "the relay's next pause backoff", resume)
	}
	requireRelayStillPaused(t, fake, resume, standIn)

	client := relay.harness.client
	ctx := testwait.Context(t)
	lookup, cancel := context.WithTimeout(ctx, time.Second)
	forgedAt, _, lookupErr := client.DirectSendReceivedAt(lookup, sessionID, messageID, 1, "4a9e7c2e-677f-4244-ac4d-077c607e7ecf", "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	cancel()
	if !forgedAt.IsZero() || !errors.Is(lookupErr, context.DeadlineExceeded) {
		t.Fatalf("the bus answered a forged receipt, before the relay reached the session, with first handling at %v (%v), want none within the lookup's second", forgedAt, lookupErr)
	}

	fake.Set(resume)
	probe := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{probe}, blocker)
	standIn.reply(probe, bus.RelayReplyDone)
	frame := standIn.receive(t, 1)[0]
	if frame.item.EventID == blocker.EventID {
		standIn.reply(frame, bus.RelayReplyDone)
		frame = standIn.receive(t, 1)[0]
	}
	if frame.item.EventID != envelopeID {
		t.Fatalf("first Send frame after the pause: envelope %s, want %s", frame.item.EventID, envelopeID)
	}
	if withholdFirstCopy {
		first := frame
		socket := relaySocket{
			session: sessionID,
			sockets: &relaySockets{client: relay.harness.client, logger: relay.relays.logger},
		}
		socket.withhold(first.msg, first.msg.Header.Get(bus.RelayHeaderSubject),
			frameVerdict{action: frameAnswerUnknown}, nil)
		frame = standIn.receive(t, 1)[0]
		if frame.item.EventID != envelopeID || frame.msg.Reply == first.msg.Reply ||
			frame.proofSubject() == "" || frame.proofSubject() != first.proofSubject() {
			t.Fatalf("want a new transport reply for the same Send and first-handling proof; got %s on %s",
				frame.item.EventID, frame.msg.Reply)
		}
	}
	var payload struct {
		Event struct {
			Payload struct {
				ID string `json:"id"`
			} `json:"payload"`
		} `json:"event"`
		Delivery struct {
			Attempt int `json:"attempt"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(frame.item.Payload), &payload); err != nil {
		t.Fatalf("decode the Send frame: %v", err)
	}
	if payload.Event.Payload.ID != messageID || payload.Delivery.Attempt != 1 {
		t.Fatalf("the Send frame names %s attempt %d, want %s attempt 1",
			payload.Event.Payload.ID, payload.Delivery.Attempt, messageID)
	}
	if frame.msg.Header.Get(relayHeaderFirstHandling) == "" {
		t.Fatal("the first live Send frame offers no first-handling receipt")
	}
	const key = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	standIn.claim(frame, key)
	standIn.reply(frame, bus.RelayReplyReceived)
	at, event, err := client.DirectSendReceivedAt(ctx, sessionID, messageID, 1, key, replyLastToken(frame.proofSubject()))
	if err != nil || at.IsZero() || event != envelopeID {
		t.Fatalf("first handling proof missing for the delayed Send %s: event %q, error %v", envelopeID, event, err)
	}
	if age := time.Since(at); age < 0 || age > time.Minute {
		t.Fatalf("the first handling of the delayed Send is dated %s, %s ago: Dispatch accepts it only as handled in the last minute", at, age)
	}
	standIn.reply(frame, bus.RelayReplyDone)
}

// The host can start handling an already queued Send after the relay retires its reply
// token on a pause, but before the oldest frame answers and lets the relay resend the Send.
func TestPausedRelayRecordsFirstHandlingOnARetiredToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, prefix string
	}{
		{"legacy", "notifications.agent."},
		{"project", "notifications.dispatch.agent.PRIV."},
		{"no_project", "notifications.dispatch.agent._."},
	} {
		t.Run(row.name, func(t *testing.T) {
			testPausedRelayRecordsFirstHandlingOnARetiredToken(t, time.Minute, row.prefix)
		})
	}
}

func TestPausedRelayRecordsFirstHandlingBeyondNinetySeconds(t *testing.T) {
	testPausedRelayRecordsFirstHandlingOnARetiredToken(t, 90*time.Second, "notifications.agent.")
}

func testPausedRelayRecordsFirstHandlingOnARetiredToken(t *testing.T, pauseAtLeast time.Duration, subjectPrefix string) {
	t.Helper()
	t.Parallel()
	rig, fake := newRelayRigUnownedOnFakeClock(t, eventPublisherBounds(t)...)
	sessionID := "ses_retired_receipt_" + id.New()
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const claimKey = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const otherKey = "4a9e7c2e-677f-4244-ac4d-077c607e7ecf"
	client := rig.harness.client
	ctx := testwait.Context(t)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, epoch))
	blocker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	subject := subjectPrefix + sessionID
	target := rig.storeEnrolledSend(t, sessionID, epoch, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a", subject)
	answered := rig.storeEnrolledSend(t, sessionID, epoch, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4b", subject)
	replacementFirst := rig.storeEnrolledSend(t, sessionID, epoch, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c", subject)
	answeredAfterPause := rig.storeEnrolledSend(t, sessionID, epoch, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4d", subject)
	leaveUnconfirmed(t, rig.consumers, sessionID, 5)
	rig.relays.setOwned(endlessTerm())
	frames := standIn.receive(t, 5)
	requireFrames(t, frames, blocker, target.item, answered.item, replacementFirst.item, answeredAfterPause.item)
	for _, frame := range frames[1:] {
		if frame.msg.Header.Get(bus.RelayHeaderSubject) != contracts.LegacyAgentSubject(sessionID) {
			t.Fatalf("Send at sequence %d was not shown as its session's own frame", frame.seq)
		}
		if frame.msg.Header.Get(relayHeaderFirstHandling) != epoch {
			t.Fatalf("Send at sequence %d did not offer first handling for the registered epoch", frame.seq)
		}
	}
	proofSubject := frames[1].proofSubject()
	standIn.reply(frames[0], relayFirstHandlingPrefix+otherKey)
	standIn.reply(frames[1], relayFirstHandlingPrefix+otherKey)
	standIn.replyOn(proofSubject, bus.RelayReplyDone)
	standIn.reply(frames[2], bus.RelayReplyReceived)
	standIn.claim(frames[2], otherKey)
	standIn.reply(frames[0], "refusal:taken:0:0:1:busy")
	testwait.Until(t, "the relay to process both replies to the answered Send", func() (bool, bool) {
		var heard bool
		withHeldRelayFrame(t, rig, frames[0], func(frame *relayFrame) { heard = frame.summaryHeard })
		return heard, heard
	})
	awaitSessionConsumerStored(t, client.Conn, sessionID)
	backoff := relayPauseFirst
	resume := expireReceiptWaitIntoPause(t, fake, backoff)
	retiredAt := fake.Now()
	for fake.Now().Sub(retiredAt) <= pauseAtLeast {
		fake.Set(resume)
		requireFrames(t, standIn.receive(t, 1), blocker)
		expireReceiptWait(t, fake)
		backoff = min(backoff*2, relayPauseMax)
		resume = fake.Now().Add(backoff)
		fake.AwaitArmedAt(t, "the relay to continue its pause", resume)
	}
	requireRelayStillPaused(t, fake, resume, standIn)
	before := rig.sessionConsumer(t, sessionID)
	proofPrefix, _, _ := strings.Cut(proofSubject, "."+sessionID+".first.")
	targetToken := replyLastToken(proofSubject)
	standIn.replyOn(proofPrefix+".ses_other.first."+targetToken, relayFirstHandlingPrefix+otherKey)
	standIn.replyOn(proofPrefix+"."+sessionID+".first.ABCDEFGHIJKLMNOPQRSTUVWXYZ", relayFirstHandlingPrefix+otherKey)
	standIn.claim(frames[2], otherKey)
	standIn.reply(frames[4], bus.RelayReplyDone)
	standIn.claim(frames[4], otherKey)
	standIn.claim(frames[1], claimKey)
	at, event, err := client.DirectSendReceivedAt(ctx, sessionID, target.message, 1, claimKey, targetToken)
	if err != nil || at.IsZero() || event != target.item.EventID {
		t.Fatalf("first handling proof missing for the exact retired publication at sequence %d: event %q, error %v", target.seq, event, err)
	}
	requireRelayStillPaused(t, fake, resume, standIn)
	after := rig.sessionConsumer(t, sessionID)
	requireSameConsumer(t, "the retired token's first handling", before, after)
	if before.AckFloor.Stream != after.AckFloor.Stream || before.AckFloor.Consumer != after.AckFloor.Consumer ||
		before.NumAckPending != after.NumAckPending {
		t.Fatalf("first handling on the retired token changed the consumer's pending acknowledgements or ack floor")
	}

	fake.Set(resume)
	probe := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{probe}, blocker)
	standIn.claim(frames[1], otherKey)
	standIn.reply(probe, bus.RelayReplyDone)
	replacement := standIn.receive(t, 1)[0]
	if replacement.item.EventID == blocker.EventID {
		standIn.reply(replacement, bus.RelayReplyDone)
		replacement = standIn.receive(t, 1)[0]
	}
	requireFrames(t, []relayedFrame{replacement}, target.item)
	if replacement.msg.Reply == frames[1].msg.Reply {
		t.Fatal("the rewound relay reused the retired frame's reply subject")
	}
	if replacement.proofSubject() != proofSubject {
		t.Fatal("the rewound relay changed the stable proof subject")
	}
	standIn.claim(replacement, otherKey)
	tail := standIn.receive(t, 3)
	requireFrames(t, tail, answered.item, replacementFirst.item, answeredAfterPause.item)
	standIn.reply(tail[1], bus.RelayReplyReceived)
	standIn.claim(frames[3], otherKey)
	standIn.reply(replacement, bus.RelayReplyDone)
	awaitAckState(t, rig.consumers, sessionID, 3, target.seq)
	if !rig.relays.lines.wait(ctx) {
		t.Fatal("the relay's receipt writes did not finish")
	}
	if wrongAt, _, err := client.DirectSendReceivedAt(ctx, sessionID, target.message, 1, claimKey, replyLastToken(frames[3].proofSubject())); err != nil || !wrongAt.IsZero() {
		t.Fatalf("the Send at sequence %d accepted another frame's token from the same session: %v", target.seq, err)
	}
	for _, item := range []relayEnrolledSend{answered, replacementFirst, answeredAfterPause} {
		rig.requireNoRelayHandling(t, sessionID, frames[1], item)
	}
	againAt, _, err := client.DirectSendReceivedAt(ctx, sessionID, target.message, 1, claimKey, targetToken)
	if err != nil || !againAt.Equal(at) {
		t.Fatalf("another claim changed first handling for the Send at sequence %d: %v", target.seq, err)
	}
}

type relayEnrolledSend struct {
	message string
	item    contracts.Envelope
	seq     uint64
}

func (rig *relayRig) storeEnrolledSend(t *testing.T, sessionID, epoch, message, subject string) relayEnrolledSend {
	t.Helper()
	ctx := testwait.Context(t)
	client := rig.harness.client
	streamID, err := client.StreamID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const text = "Take this as my next turn."
	event := messagePayloadForRelaySend(t, sessionID, message, text)
	payload := payloadJSON(t, map[string]any{"event": event, "delivery": map[string]any{"attempt": 1, "mode": "steer"}})
	item := contracts.AgentSendEnvelope(sessionID, message+":steer", contracts.Message{Source: "dispatch", Text: text, Payload: &payload})
	item.Topic = subject
	ack, err := client.PublishEnrolledDirectSend(ctx, subject, item, bus.KeyedMsgID(item, contracts.LegacyAgentSubject(sessionID)), listenerwire.DirectSend{MessageID: message, Attempt: 1}, epoch)
	if err != nil || ack.Duplicate || ack.Sequence == 0 {
		t.Fatalf("store the Send: %+v, %v", ack, err)
	}
	if err := client.RecordDirectSendOrigin(ctx, bus.DirectSendAttempt{Session: sessionID, Message: message, Attempt: 1},
		bus.DirectSendPublication{StreamID: streamID, Sequence: ack.Sequence, EventID: item.EventID, Epoch: epoch}); err != nil {
		t.Fatalf("record the Send origin: %v", err)
	}
	return relayEnrolledSend{message: message, item: item, seq: ack.Sequence}
}

func messagePayloadForRelaySend(t *testing.T, sessionID, messageID, text string) map[string]any {
	t.Helper()
	const name = "a person's direct message, as the API's frame carries it"
	var event map[string]any
	if err := json.Unmarshal([]byte(dispatchEventJSON(t, name)), &event); err != nil {
		t.Fatalf("decode %s's %q: %v", dispatchFramesFile, name, err)
	}
	payload, ok := event["payload"].(map[string]any)
	if !ok {
		t.Fatalf("%s's %q carries no message", dispatchFramesFile, name)
	}
	payload["id"], payload["body"], payload["target"] = messageID, text, "session:"+sessionID
	return event
}

func TestReplacedRelayRecordsFirstHandlingForTheSameReceiver(t *testing.T) {
	testReplacedRelayReceipt(t, true, true)
}

func TestReplacedRelayRefusesFirstHandlingForADifferentReceiver(t *testing.T) {
	testReplacedRelayReceipt(t, false, true)
}

func TestReplacedRelayRefusesRetiredFirstHandlingAfterReplacementReplies(t *testing.T) {
	testReplacedRelayReceipt(t, true, false)
}

// The host sees only the middle delivery of this Send. The first and last frames
// went out over NATS but the host never added them to its pending queue.
func TestPausedRelayRecordsFirstHandlingFromTheOnlyBufferedDelivery(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigUnownedOnFakeClock(t, eventPublisherBounds(t)...)
	sessionID := "ses_middle_receipt_" + id.New()
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const claimKey = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, epoch))
	blocker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	send := rig.storeEnrolledSend(t, sessionID, epoch, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a", contracts.LegacyAgentSubject(sessionID))
	leaveUnconfirmed(t, rig.consumers, sessionID, 2)
	rig.relays.setOwned(endlessTerm())
	var buffered relayedFrame
	var replies [3]string
	var proofSubject string
	for i := range replies {
		frames := standIn.receive(t, 2)
		requireFrames(t, frames, blocker, send.item)
		if frames[1].msg.Header.Get(relayHeaderFirstHandling) != epoch {
			t.Fatal("the Send did not offer first handling")
		}
		replies[i] = frames[1].msg.Reply
		if slices.Contains(replies[:i], replies[i]) {
			t.Fatal("rewind did not issue a distinct transport reply")
		}
		if i == 0 {
			proofSubject = frames[1].proofSubject()
		} else if frames[1].proofSubject() != proofSubject {
			t.Fatal("rewind changed the publication's proof subject")
		}
		if i == 1 {
			buffered = frames[1]
		}
		awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
		resume := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
		if i < len(replies)-1 {
			fake.Set(resume)
			probe := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{probe}, blocker)
			standIn.reply(probe, bus.RelayReplyReceived)
		}
	}
	standIn.claim(buffered, claimKey)
	token := replyLastToken(buffered.proofSubject())
	at, event, err := rig.harness.client.DirectSendReceivedAt(testwait.Context(t), sessionID, send.message, 1, claimKey, token)
	if err != nil || at.IsZero() || event != send.item.EventID {
		t.Fatalf("first handling proof missing for the only buffered delivery at sequence %d: event %q, error %v", send.seq, event, err)
	}
}

func countFirstHandlingReads(t *testing.T, url string) *atomic.Int32 {
	t.Helper()
	watching := testnats.Connect(t, url)
	t.Cleanup(watching.Close)
	reads := &atomic.Int32{}
	if _, err := watching.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		if bytes.Contains(msg.Data, []byte(bus.DirectSendReceiptPrefix+"handled.")) {
			reads.Add(1)
		}
	}); err != nil {
		t.Fatalf("watch the reads of the stream: %v", err)
	}
	if err := watching.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watch of the reads: %v", err)
	}
	return reads
}

func TestAFirstHandlingRecordWhoseAnswerNeverComesIsReadBackWithinItsLimits(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_unanswered_receipt"
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const claimKey = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	writes, steps := newRelayBounds(), newRelayBounds()
	client := relayRigClient(t, proxy.URL(), answeredPublishes(t), bus.WithClock(writes))
	rig := newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)
	rig.relays.cfg.clock = steps
	standIn := startSessionStandIn(t, url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, epoch))
	send := rig.storeEnrolledSend(t, sessionID, epoch, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a", contracts.LegacyAgentSubject(sessionID))
	rig.relays.setOwned(endlessTerm())
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, send.item)
	stream, err := client.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	unanswered := proxy.WithholdPublishAck(bus.Stream, stream.State.LastSeq+1)
	looks := countFirstHandlingReads(t, url)
	standIn.claim(frame, claimKey)
	testwait.Receive(t, "the first handling to be stored with its answer withheld", unanswered.Held())
	steps.AwaitArmedAt(t, "the relay's limit on its record", steps.Now().Add(500*time.Millisecond))
	writes.AwaitArmedAt(t, "the record's limit on its write", writes.Now().Add(250*time.Millisecond))
	writes.Advance(250 * time.Millisecond)
	if !rig.relays.lines.wait(testwait.Context(t)) {
		t.Fatal("the relay did not finish its record once the write's limit had passed")
	}
	if logs := rig.harness.logs.String(); strings.Contains(logs, "session relay could not record first handling") {
		t.Fatalf("the relay did not find its own record after its write's limit:\n%s", logs)
	}
	testwait.Until(t, "the relay's read of its own record", func() (string, bool) {
		seen := looks.Load()
		return fmt.Sprintf("%d reads", seen), seen >= 1
	})
	at, event, err := client.DirectSendReceivedAt(testwait.Context(t), sessionID, send.message, 1, claimKey, replyLastToken(frame.proofSubject()))
	if err != nil || at.IsZero() || event != send.item.EventID {
		t.Fatalf("first handling proof missing for the unanswered write at sequence %d: event %q, error %v", send.seq, event, err)
	}
}

func TestUnrelatedRelayReceiptsCannotEvictAPendingClaim(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	const waiting, other = "ses_proof_waiting", "ses_proof_other"
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	streams := make(map[string]string, 2)
	for _, sessionID := range []string{waiting, other} {
		standIn := startSessionStandIn(t, rig.url, sessionID, nil)
		rig.subscribe(t, consumerRegistration(sessionID, epoch))
		marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, marker)
		streams[sessionID] = frame.msg.Header.Get(bus.RelayHeaderStreamID)
	}
	ctx := testwait.Context(t)
	pendingRun, otherRun := &relayRun{sessionID: waiting}, &relayRun{sessionID: other}
	key := func(sessionID string, seq uint64) relayReceiptPublication {
		return relayReceiptPublication{
			attempt:     bus.DirectSendAttempt{Session: sessionID, Attempt: 1},
			publication: bus.DirectSendPublication{StreamID: streams[sessionID], Sequence: seq, Epoch: epoch},
		}
	}
	m := rig.relays
	pending := m.proofForFrame(ctx, pendingRun, key(waiting, 1))
	if pending == "" {
		t.Fatal("the waiting session did not obtain its pending proof")
	}
	for i := 1; i <= relayProofLimit; i++ {
		subject := m.proofForFrame(ctx, otherRun, key(other, uint64(i)))
		m.framesMu.Lock()
		decided := m.settleProofLocked(other, replyLastToken(subject))
		m.framesMu.Unlock()
		if subject == "" || decided == nil {
			t.Fatalf("ordinary reply %d did not close the other session's proof", i)
		}
	}
	m.framesMu.Lock()
	claimed := m.settleProofLocked(waiting, replyLastToken(pending))
	m.framesMu.Unlock()
	if claimed == nil {
		t.Fatal("ordinary replies for another session evicted the pending first-handling claim")
	}
}

func testReplacedRelayReceipt(t *testing.T, sameReceiver, originalFirst bool) {
	t.Helper()
	t.Parallel()
	rig, _ := newRelayRigUnownedOnFakeClock(t, eventPublisherBounds(t)...)
	sessionID := "ses_replaced_receipt_" + id.New()
	const receiver = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e"
	const initialEpoch = receiver + ".09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	reconnectEpoch := receiver + ".4a9e7c2e-677f-4244-ac4d-077c607e7ecf"
	if !sameReceiver {
		reconnectEpoch = "receipt-v1-6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4e.4a9e7c2e-677f-4244-ac4d-077c607e7ecf"
	}
	const claimKey = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, initialEpoch))
	send := rig.storeEnrolledSend(t, sessionID, initialEpoch, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4e", contracts.LegacyAgentSubject(sessionID))
	rig.relays.setOwned(endlessTerm())
	original := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, send.item)
	if original.msg.Header.Get(relayHeaderFirstHandling) != initialEpoch {
		t.Fatal("the Send did not offer first handling for the original connection")
	}
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	var run *relayRun
	withHeldRelayFrame(t, rig, original, func(frame *relayFrame) { run = frame.run })

	restarting, release := make(chan struct{}), make(chan struct{})
	var held, released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	rig.deps.consumers.consumers.SetInfoFault(func(string) error {
		select {
		case <-run.done:
			held.Do(func() { close(restarting) })
			<-release
		default:
		}
		return nil
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })
	registered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		rig.mux.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, reconnectEpoch))))
		registered <- answer
	}()
	testwait.Receive(t, "the first consumer read after the original relay ended", restarting)

	if originalFirst {
		standIn.claim(original, claimKey)
	}
	wantProof := sameReceiver && originalFirst
	if wantProof {
		token := replyLastToken(original.proofSubject())
		at, event, err := rig.harness.client.DirectSendReceivedAt(testwait.Context(t), sessionID, send.message, 1, claimKey, token)
		if err != nil || at.IsZero() || event != send.item.EventID {
			t.Fatalf("first handling proof missing after the same receiver reconnected at sequence %d: event %q, error %v", send.seq, event, err)
		}
	}
	letGo()
	if answer := testwait.Receive(t, "the reconnected session's registration to be answered", registered); answer.Code != http.StatusOK {
		t.Fatalf("the reconnected session's registration: status %d: %s", answer.Code, answer.Body.String())
	}
	replacement := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{replacement}, send.item)
	if replacement.msg.Reply == original.msg.Reply {
		t.Fatal("the replacement run reused the original reply subject")
	}
	if !sameReceiver {
		if replacement.proofSubject() != "" {
			t.Fatal("the different receiver was offered a first-handling proof")
		}
		standIn.reply(replacement, relayFirstHandlingPrefix+claimKey)
	} else if !originalFirst {
		standIn.reply(replacement, bus.RelayReplyReceived)
		standIn.claim(original, claimKey)
	}
	standIn.reply(replacement, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, send.seq)
	if !wantProof {
		rig.requireNoRelayHandling(t, sessionID, original, send)
	}
}

func TestPausedRelayRefusesRetiredFirstHandlingAfterBindingLoss(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigUnownedOnFakeClock(t, eventPublisherBounds(t)...)
	sessionID := "ses_lost_receipt_" + id.New()
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const claimKey = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, epoch))
	blocker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	send := rig.storeEnrolledSend(t, sessionID, epoch, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4f", contracts.LegacyAgentSubject(sessionID))
	leaveUnconfirmed(t, rig.consumers, sessionID, 2)
	rig.relays.setOwned(endlessTerm())
	frames := standIn.receive(t, 2)
	requireFrames(t, frames, blocker, send.item)
	var run *relayRun
	withHeldRelayFrame(t, rig, frames[0], func(frame *relayFrame) { run = frame.run })
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
	if frames[1].proofSubject() == "" {
		t.Fatal("the Send must offer a first-handling proof before the relay loses its binding")
	}

	rig.relays.clearOwned(nil)
	testwait.Receive(t, "the run to end after the binding was lost", run.done)
	standIn.claim(frames[1], claimKey)

	rig.relays.setOwned(endlessTerm())
	replacements := standIn.receive(t, 2)
	requireFrames(t, replacements, blocker, send.item)
	standIn.claim(frames[1], claimKey)
	for _, frame := range replacements {
		standIn.reply(frame, bus.RelayReplyDone)
	}
	awaitAcked(t, rig.consumers, sessionID, send.seq)
	rig.requireNoRelayHandling(t, sessionID, frames[1], send)
}

func (rig *relayRig) requireNoRelayHandling(t *testing.T, sessionID string, frame relayedFrame, send relayEnrolledSend) {
	t.Helper()
	ctx := testwait.Context(t)
	if !rig.relays.lines.wait(ctx) {
		t.Fatal("the relay's receipt writes did not finish")
	}
	streamID := frame.msg.Header.Get(bus.RelayHeaderStreamID)
	subject := fmt.Sprintf("%shandled.%s.%s.1.%s.%d.%s", bus.DirectSendReceiptPrefix, sessionID, send.message, streamID, send.seq, send.item.EventID)
	if _, err := rig.harness.client.LastStoredMessage(ctx, subject); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("Send at sequence %d should have no first handling record, got %v", send.seq, err)
	}
}

func TestRelayRefreshesTheConfirmedFloorWhenItsProofStateFills(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigUnownedOnFakeClock(t, eventPublisherBounds(t)...)
	sessionID := "ses_proof_floor_" + id.New()
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const key = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, epoch))
	rig.relays.setOwned(endlessTerm())
	marker, floor := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, marker)
	standIn.reply(frame, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, floor)

	streamID := frame.msg.Header.Get(bus.RelayHeaderStreamID)
	proofs := newRelaySessionProofs(receiptEpochReceiver(epoch), streamID)
	for i := range relayProofLimit {
		proof := proofs.add(rig.relays.inbox, relayReceiptPublication{
			attempt:     bus.DirectSendAttempt{Session: sessionID, Attempt: 1},
			publication: bus.DirectSendPublication{StreamID: streamID, Sequence: floor, EventID: strconv.Itoa(i), Epoch: epoch},
		})
		proof.settled = true
	}
	overflow := relayReceiptPublication{
		attempt:     bus.DirectSendAttempt{Session: sessionID, Attempt: 1},
		publication: bus.DirectSendPublication{StreamID: streamID, Sequence: floor, EventID: "overflow", Epoch: epoch},
	}
	if proof := proofs.add(rig.relays.inbox, overflow); proof != nil ||
		len(proofs.byPublication) != relayProofLimit || len(proofs.byToken) != relayProofLimit {
		t.Fatal("a full session should refuse new proof state rather than evicting a decision")
	}
	rig.relays.framesMu.Lock()
	if rig.relays.proofs == nil {
		rig.relays.proofs = make(map[string]*relaySessionProofs)
	}
	rig.relays.proofs[sessionID] = proofs
	rig.relays.framesMu.Unlock()

	send := rig.storeEnrolledSend(t, sessionID, epoch, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4f", contracts.LegacyAgentSubject(sessionID))
	next := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{next}, send.item)
	standIn.claim(next, key)
	at, event, err := rig.harness.client.DirectSendReceivedAt(testwait.Context(t), sessionID, send.message, 1, key, replyLastToken(next.proofSubject()))
	if err != nil || at.IsZero() || event != send.item.EventID {
		t.Fatalf("the full proof state did not reclaim the confirmed floor: %q, %v", event, err)
	}
}

func testPausedRelayProbeRewinds(t *testing.T, resume string) {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	sessionID := "ses_paused_probe_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	rig.post(t, "/v1/roles/set", `{"session_id":"`+sessionID+`","role":"paused-probe"}`)
	reached, release := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		relayClaimRead: func(string) error {
			select {
			case reached <- struct{}{}:
			default:
			}
			<-release
			return nil
		},
	})
	rig.relays.setOwned(endlessTerm())
	rig.answerFirst(t, standIn, sessionID)
	first, _ := rig.storeEvent(t, agent)
	barrier := listenerTestEnvelope(agent, "relay-test-"+id.New())
	barrier.Role = "paused-probe"
	if _, err := rig.harness.client.JS().Publish(agent, marshalListenerEnvelope(t, barrier)); err != nil {
		t.Fatal(err)
	}
	hidden, hiddenSeq := rig.storeEvent(t, agent)
	original := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, first)
	testwait.Receive(t, "the relay to stop before publishing the role frame", reached)
	prefetch := testwait.Context(t)
	prefetched := "no read of the consumer answered"
	testwait.Until(t, "the server to prefetch the message the relay has not read", func() (string, bool) {
		info, err := rig.consumers.Info(prefetch, sessionID)
		if err != nil {
			if testwait.PastGiveUp(prefetch) {
				return fmt.Sprintf("%s; the next read of the consumer had no answer by the give-up: %v", prefetched, err), false
			}
			t.Fatal(err)
		}
		prefetched = fmt.Sprintf("delivered through stream sequence %d", info.Delivered.Stream)
		return prefetched, info.Delivered.Stream >= hiddenSeq
	})
	expired := fake.Now().Add(relayReceiptWait)
	backoff, pause := expired.Add(relayPauseFirst), relayPauseFirst
	setWhenArmed(t, fake, expired, "no timer due at the end of the held relay's first pause", func(armed []time.Time) bool {
		return !slices.ContainsFunc(armed, backoff.Equal)
	})
	letGo()
	requireFrames(t, standIn.receive(t, 1), barrier)
	fake.AwaitArmedAt(t, "the initial pause with an unseen prefetched message", backoff)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	readConsumer := func() *jetstream.ConsumerInfo {
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	before := readConsumer()
	probe := original
	for range 3 {
		fake.Set(backoff)
		probe = standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{probe}, first)
		after := readConsumer()
		if after.Name != before.Name || !after.Created.Equal(before.Created) {
			t.Fatalf("a silent pause probe recreated consumer %s (%s) as %s (%s)",
				before.Name, before.Created, after.Name, after.Created)
		}
		if after.NumAckPending != before.NumAckPending || after.Delivered.Consumer != before.Delivered.Consumer || after.Delivered.Stream != before.Delivered.Stream {
			t.Fatalf("a silent probe changed the consumer's delivery state: before %+v, after %+v", before, after)
		}
		expireReceiptWait(t, fake)
		pause = min(2*pause, relayPauseMax)
		backoff = fake.Now().Add(pause)
		fake.AwaitArmedAt(t, "the next silent pause backoff", backoff)
		requireRelayStillPaused(t, fake, backoff, standIn)
		standIn.reply(probe, "not-a-reply")
	}
	later, _ := rig.storeEvent(t, agent)
	answer := resume
	if resume == "registration" {
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		probe = standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{probe}, first)
		requireSameConsumer(t, "a same-epoch registration's probe", before, readConsumer())
		answer = bus.RelayReplyReceived
	}
	standIn.reply(probe, answer)
	frames := standIn.receive(t, 1)
	standIn.reply(frames[0], bus.RelayReplyReceived)
	again := []contracts.Envelope{first, barrier, hidden, later}
	if answer == bus.RelayReplyDone && frames[0].item.EventID != first.EventID {
		again = again[1:]
	}
	frames = append(frames, standIn.receive(t, len(again)-1)...)
	requireFrames(t, frames, again...)
	requireSameConsumer(t, "the rewind that brought the unseen prefetched message", before, readConsumer())
	for _, frame := range frames {
		standIn.reply(frame, bus.RelayReplyDone)
	}
	awaitAcked(t, rig.consumers, sessionID, frames[len(frames)-1].seq)
	requireOnePause(t, rig, sessionID)
}

func testPausedRelayProbeRevalidates(t *testing.T, change string) {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	sessionID := "ses_probe_revalidate_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	if change == "admission" {
		rig.relays.repositories = &edgeRepositories{}
		rig.deps.consumers.admissions.admitUnstored(sessionID, []string{"PRIV"})()
	}
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if change == "admission" {
		rig.storeProjects(t, sessionID, "PRIV")
	}
	old, _ := rig.storeEvent(t, agent)
	rig.relays.setOwned(endlessTerm())
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, old)
	var run *relayRun
	withHeldRelayFrame(t, rig, frame, func(held *relayFrame) { run = held.run })
	backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	switch change {
	case "removed":
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, frame.seq); err != nil {
			t.Fatal(err)
		}
	case "stream identity":
		info, err := rig.harness.client.JS().StreamInfo(bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		info.Config.Metadata[bus.StreamIDMetadataKey] = "probe-replacement"
		if _, err := rig.harness.client.JS().UpdateStream(&info.Config); err != nil {
			t.Fatal(err)
		}
	case "consumer removed", "consumer replaced":
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, info.Name); err != nil {
			t.Fatal(err)
		}
		if change == "consumer replaced" {
			if _, err := rig.consumers.Ensure(testwait.Context(t), sessionID, []string{agent}, frame.seq); err != nil {
				t.Fatal(err)
			}
		}
	case "admission":
		rig.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(string) bool { return true })
	}
	marker, _ := rig.storeEvent(t, agent)
	fake.Set(backoff)
	switch change {
	case "stream identity":
		replayed := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{replayed}, old)
		if got := replayed.msg.Header.Get(bus.RelayHeaderStreamID); got != "probe-replacement" {
			t.Fatalf("the probe sent the remembered stream identity %q after replacement", got)
		}
		standIn.reply(replayed, bus.RelayReplyReceived)
		standIn.noneBefore(t, marker)
	case "consumer replaced":
		replayed := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{replayed}, old)
		if replayed.msg.Reply == frame.msg.Reply {
			t.Fatal("the probe reused a reply token and acker from the replaced consumer")
		}
		standIn.reply(replayed, bus.RelayReplyReceived)
		standIn.noneBefore(t, marker)
	case "admission", "consumer removed":
		if change == "consumer removed" {
			outlastMissingConsumer(t, fake, backoff)
		}
		testwait.Receive(t, "the relay without admission or a consumer to end", run.done)
		if err := rig.relays.delivery.consumers.Publish(testwait.Context(t), &natsgo.Msg{
			Subject: bus.DeliverSubject(sessionID),
			Header:  natsgo.Header{bus.RelayHeaderStreamSeq: []string{"0"}},
			Data:    marshalListenerEnvelope(t, marker),
		}, nil); err != nil {
			t.Fatal(err)
		}
		standIn.noneBefore(t, marker)
	default:
		standIn.noneBefore(t, marker)
	}
}

func testPausedProbeStaleDoneAfterStreamReplacement(t *testing.T) {
	t.Helper()
	rig := newRelayRigUnownedWith(t, relayPauseFirst, relayPauseMax, bus.WithKeepInterval(time.Hour))
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	sessionID := "ses_probe_stale_done_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	msgA, seqA := rig.storeEvent(t, agent)
	if seqA != 1 {
		t.Fatalf("incarnation A stored %s at seq %d, want 1", msgA.EventID, seqA)
	}
	rig.relays.setOwned(endlessTerm())
	oldFrame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{oldFrame}, msgA)
	expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)

	js := rig.harness.client.JS()
	streamInfo, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read stream incarnation A: %v", err)
	}
	cfg := streamInfo.Config
	cfg.Metadata = maps.Clone(cfg.Metadata)
	if cfg.Metadata == nil {
		cfg.Metadata = map[string]string{}
	}
	newStreamID := "incarnation-b-" + id.New()
	cfg.Metadata[bus.StreamIDMetadataKey] = newStreamID
	if err := js.DeleteStream(bus.Stream); err != nil {
		t.Fatalf("delete stream incarnation A: %v", err)
	}
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatalf("create stream incarnation B: %v", err)
	}

	msgB, seqB := rig.storeEvent(t, agent)
	if seqB != 1 {
		t.Fatalf("incarnation B stored %s at seq %d, want 1", msgB.EventID, seqB)
	}
	ctx := testwait.Context(t)
	startB, err := rig.consumers.Ensure(ctx, sessionID, []string{agent}, 1)
	if err != nil {
		t.Fatalf("recreate consumer on incarnation B: %v", err)
	}
	pullB, err := rig.consumers.Pull(ctx, sessionID, startB.Name, nil)
	if err != nil {
		t.Fatalf("pull consumer on incarnation B: %v", err)
	}
	pulledB, err := pullB.Next(ctx)
	if err != nil {
		t.Fatalf("pull msgB on incarnation B: %v", err)
	}
	if pulledB.StreamSeq != 1 {
		t.Fatalf("incarnation B delivered seq %d, want 1", pulledB.StreamSeq)
	}
	pullB.Stop()
	awaitAckState(t, rig.consumers, sessionID, 1, 0)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)

	markerB, _ := rig.storeEvent(t, agent)

	standIn.reply(oldFrame, bus.RelayReplyDone)
	first := standIn.receive(t, 1)[0]
	if first.item.EventID != msgB.EventID || first.seq != 1 {
		info, _ := rig.consumers.Info(ctx, sessionID)
		t.Fatalf("old probe done acknowledged incarnation B seq 1 (%s): next frame was seq %d (%s), consumer=%+v",
			msgB.EventID, first.seq, first.item.EventID, info)
	}
	if got := first.msg.Header.Get(bus.RelayHeaderStreamID); got != newStreamID {
		t.Fatalf("replayed msgB carried stream id %q, want %q", got, newStreamID)
	}
	standIn.reply(first, bus.RelayReplyReceived)
	second := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{first, second}, msgB, markerB)
	standIn.reply(second, bus.RelayReplyDone)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)
	info, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read consumer on incarnation B: %v", err)
	}
	if info.NumAckPending != 1 || info.AckFloor.Stream != 0 {
		t.Fatalf("incarnation B consumer has NumAckPending=%d AckFloor=%d, want 1 and 0",
			info.NumAckPending, info.AckFloor.Stream)
	}
}

func TestSessionConsumerUnreachableSessionResumesAtOnceWhenItRegisters(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigOnFakeClock(t)
	const sessionID = "ses_unreachable_registers"
	standIn, e1, e2, deadline := pauseSessionRelay(t, rig, fake, sessionID)

	requireRelayStillPaused(t, fake, deadline, standIn)
	standIn.silent.Store(false)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	probe := standIn.receive(t, 1)[0]
	next := standIn.receive(t, 1)[0]
	if next.item.EventID == e1.EventID {
		next = standIn.receive(t, 1)[0]
	}
	requireFrames(t, []relayedFrame{probe, next}, e1, e2)
	rig.noneThroughMarker(t, standIn, sessionID)
	requireOnePause(t, rig, sessionID)
}

func pauseSessionRelay(t *testing.T, rig *relayRig, fake *clocktest.Fake, sessionID string) (*sessionStandIn, contracts.Envelope, contracts.Envelope, time.Time) {
	t.Helper()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	before, beforeSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), before)
	awaitAcked(t, rig.consumers, sessionID, beforeSeq)

	standIn.silent.Store(true)
	unanswered, _ := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), unanswered)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	deadline := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
	duringPause, _ := rig.storeEvent(t, agent)
	return standIn, unanswered, duringPause, deadline
}

func requireRelayStillPaused(t *testing.T, fake *clocktest.Fake, deadline time.Time, standIn *sessionStandIn) {
	t.Helper()
	armed := fake.Armed()
	if !slices.ContainsFunc(armed, deadline.Equal) {
		t.Fatalf("the relay's pause timer at %s is not armed before resume: %v", deadline, armed)
	}
	select {
	case frame := <-standIn.frames:
		t.Fatalf("the session received seq %d event %s before the pause ended", frame.seq, frame.item.EventID)
	default:
	}
}

func requireOnePause(t *testing.T, rig *relayRig, sessionID string) {
	t.Helper()
	logs := rig.harness.logs.String()
	if lines := len(edgeSessionLogLines(logs, "INFO", relayPausedPrefix, sessionID)); lines != 1 {
		t.Fatalf("the pause for %s was logged %d times, want once for the episode:\n%s", sessionID, lines, logs)
	}
}

func TestSessionConsumerEventPublishedJustAfterAFollowIsRelayed(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_follow"
	const topic = "notifications.dispatch.issue.FOLLOW.>"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	before, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), before)

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	followed, _ := rig.storeEvent(t, "notifications.dispatch.issue.FOLLOW.comment")
	requireFrames(t, standIn.receive(t, 1), followed)
}

func TestSessionConsumerRelaySubjectIsNotStored(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_not_stored"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	first, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	second, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 2), first, second)

	info, err := rig.harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: bus.DeliverSubjectPrefix + ">"})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if len(info.State.Subjects) != 0 {
		t.Fatalf("the stream holds messages on relay subjects: %v", info.State.Subjects)
	}
	if _, err := rig.harness.client.JS().GetLastMsg(bus.Stream, bus.DeliverSubject(sessionID)); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the stream's last message on %s: %v, want none", bus.DeliverSubject(sessionID), err)
	}
}

func TestSessionConsumerFramesStoredWhileTheOwnerWasDownArriveAfterItsRestart(t *testing.T) {
	t.Parallel()
	binary := heldRequestWaitListenerBinary(t)
	uri := testnats.URL(t)
	const machineID = "relay-owner"
	listener := startListenerProcess(t, binary, uri, machineID)
	listener.waitHealthy(t)
	sessionID := "ses_owner_killed_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	midFlight := newEnvelope("agent", agent, "in flight when the listener died")
	var midFlightSeen atomic.Bool
	standIn := startSessionStandIn(t, uri, sessionID, func(frame relayedFrame) []string {
		if frame.item.EventID == midFlight.EventID && !midFlightSeen.Swap(true) {
			return []string{bus.RelayReplyReceived}
		}
		return answerDone(frame)
	})
	consumers := observeConsumers(t, uri)
	postListener(t, listener.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
	publisher := connectPublisher(t, uri)
	before := newEnvelope("agent", agent, "before the kill")
	publish(t, publisher, before)
	requireFrames(t, standIn.receive(t, 1), before)
	info, err := consumers.Info(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the session's consumer: %v", err)
	}
	awaitAcked(t, consumers, sessionID, info.Delivered.Stream)
	publish(t, publisher, midFlight)
	requireFrames(t, standIn.receive(t, 1), midFlight)

	if err := listener.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the listener: %v", err)
	}
	testwait.Receive(t, "the killed listener to exit", listener.Exited)
	var down []contracts.Envelope
	for i := range 3 {
		item := newEnvelope("agent", agent, fmt.Sprintf("while the listener was down %d", i))
		publish(t, publisher, item)
		down = append(down, item)
	}

	awaitSessionConsumerStored(t, publisher.Conn, sessionID)
	restarted := startListenerProcess(t, binary, uri, machineID)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the restarted listener's output:\n%s", restarted.Output.String())
		}
	})
	frames := standIn.receive(t, 4)
	requireFrames(t, frames, append([]contracts.Envelope{midFlight}, down...)...)
	marker := standIn.noneThroughPublishedMarker(t, publisher, agent, "after the restarted listener caught up")
	awaitAcked(t, consumers, sessionID, marker.seq)
}

func TestSessionConsumerRelayLosingItsSessionReturnsTheMessageItHolds(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	sessionID := "ses_relay_lost_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, stored)
	delays := recordRelayNaks(t, rig, frames)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)

	rig.relays.clearOwned(nil)
	requireWholeRelayHandOver(t, rig, sessionID, 1)
	requireImmediateRelayNaks(t, delays, len(frames))
	ctx := testwait.Context(t)
	pull, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID), nil)
	if err != nil {
		t.Fatalf("pull the session's consumer as its next owner: %v", err)
	}
	defer pull.Stop()
	msg, err := pull.Next(ctx)
	if err != nil || msg.StreamSeq != seq || msg.Delivered != 2 {
		t.Fatalf("the session's next owner was delivered seq %d (delivery %d), %v; want the message the cancelled relay held, seq %d, as delivery 2 rather than after bus.SessionConsumerAckWait (%s)",
			msg.StreamSeq, msg.Delivered, err, seq, bus.SessionConsumerAckWait)
	}
}

func TestSessionConsumerRelayHandOverThatReachesNoServerSaysSo(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	sessionID := "ses_relay_handover_lost_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), stored)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)

	rig.deps.consumers.close()
	rig.relays.clearOwned(nil)

	const failed = "session relay stopped; it could not give the server back every message it held, and each one it did not is delivered again only after the consumer's ack wait"
	const whole = "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait"
	awaitLogLine(t, rig, failed)
	logs := rig.harness.logs.String()
	var reports []map[string]any
	for _, record := range warnLinesNaming(logs, sessionID) {
		if record["msg"] == failed {
			reports = append(reports, record)
		}
	}
	if len(reports) != 1 {
		t.Fatalf("%d WARN records report a failed hand-over of session %s, want exactly 1:\n%s", len(reports), sessionID, logs)
	}
	report := reports[0]
	if returned, ok := report["returned"].(float64); !ok || returned != 0 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 0: it reached the server with nothing at all:\n%v", sessionID, report["returned"], report)
	}
	failure, _ := report["error"].(string)
	if !strings.Contains(failure, "the relay of session") {
		t.Fatalf("the hand-over line of session %s names error %q, want it naming the relay's own naks, which failed:\n%v", sessionID, failure, report)
	}
	if !strings.Contains(failure, "could not be drained") {
		t.Fatalf("the hand-over line of session %s names error %q, want it naming the drain of its pull, which failed:\n%v", sessionID, failure, report)
	}
	if strings.Contains(logs, whole) {
		t.Fatalf("the run reported a whole hand-over as well, having reached the server with nothing at all:\n%s", logs)
	}
}

func TestARelayWhosePullTheCloseEndedBeforeItLostTheSessionStillSaysItsHandOverFailed(t *testing.T) {
	t.Parallel()
	rig := newRelayRigReceipt(t, relayPauseFirst, relayPauseMax, 30*time.Second)
	sessionID := "ses_relay_lost_pull_handover_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.collect(t, 1, 5*time.Second), stored)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)

	rig.deps.consumers.close()
	const pullLost = "session relay lost its NATS connection to pull the session's consumer; it restarts at the ack floor once the connection is back"
	testwait.Eventually(t, "the relay of session "+sessionID+" to log "+pullLost, func() bool {
		return len(linesIn(rig.harness.logs.String(), pullLost, map[string]any{"session_id": sessionID})) > 0
	})
	rig.relays.clearOwned(nil)

	const failed = "session relay stopped; it could not give the server back every message it held, and each one it did not is delivered again only after the consumer's ack wait"
	const whole = "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait"
	awaitLogLine(t, rig, failed)
	logs := rig.harness.logs.String()
	var reports []map[string]any
	for _, record := range warnLinesNaming(logs, sessionID) {
		if record["msg"] == failed {
			reports = append(reports, record)
		}
	}
	if len(reports) != 1 {
		t.Fatalf("%d WARN records report a failed hand-over of session %s, want exactly 1:\n%s", len(reports), sessionID, logs)
	}
	report := reports[0]
	if returned, ok := report["returned"].(float64); !ok || returned != 0 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 0: it reached the server with nothing at all:\n%v", sessionID, report["returned"], report)
	}
	failure, _ := report["error"].(string)
	if !strings.Contains(failure, "the relay of session") {
		t.Fatalf("the hand-over line of session %s names error %q, want it naming the relay's own naks, which failed:\n%v", sessionID, failure, report)
	}
	if !strings.Contains(failure, "could not be drained") {
		t.Fatalf("the hand-over line of session %s names error %q, want it naming the drain of its pull, which failed:\n%v", sessionID, failure, report)
	}
	if strings.Contains(logs, whole) {
		t.Fatalf("the run reported a whole hand-over as well, having reached the server with nothing at all:\n%s", logs)
	}
}

func TestARelayWhosePullFailedBeforeItLostTheSessionStillSaysItsHandOverFailed(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig.relays.receiptWait = 10 * time.Minute
	sessionID := "ses_relay_failed_pull_handover_" + id.New()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	agent := contracts.LegacyAgentSubject(sessionID)
	shown, _ := rig.storeEvent(t, agent)
	last := listenerTestEnvelope(agent, "relay-test-"+id.New())
	last.Role = "relay-failed-pull"
	if _, err := rig.harness.client.JS().Publish(agent, marshalListenerEnvelope(t, last)); err != nil {
		t.Fatalf("store the role message on %s: %v", agent, err)
	}
	leaveUnconfirmed(t, rig.consumers, sessionID, 2)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerReceived)
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	var released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	refused := errors.New("the row held the relay in its claim read and refused the read")
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		relayClaimRead: func(string) error {
			select {
			case reached <- struct{}{}:
			default:
			}
			<-release
			return refused
		},
	})
	rig.relays.setOwned(endlessTerm())
	select {
	case <-reached:
	case <-time.After(time.Minute):
		t.Fatalf("the relay of session %s did not reach the role message, the last of the 2 messages its pull request asks for, within 1m", sessionID)
	}
	rig.awaitFrameAnswered(t, standIn, shown)

	rig.deps.consumers.close()
	letGo()
	const pullFailed = "session relay pull ended; restarting at the ack floor"
	var ended []map[string]any
	testwait.Eventually(t, "the relay of session "+sessionID+" to log "+pullFailed, func() bool {
		ended = linesIn(rig.harness.logs.String(), pullFailed, map[string]any{"session_id": sessionID})
		return len(ended) > 0
	})
	if failure, _ := ended[0]["error"].(string); !strings.Contains(failure, natsgo.ErrConnectionClosed.Error()) {
		t.Fatalf("the pull of session %s ended with error %q, want the publish of its next pull request failing on the closed connection (%q):\n%v", sessionID, failure, natsgo.ErrConnectionClosed, ended[0])
	}
	rig.relays.clearOwned(nil)

	const failed = "session relay stopped; it could not give the server back every message it held, and each one it did not is delivered again only after the consumer's ack wait"
	const whole = "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait"
	awaitLogLine(t, rig, failed)
	logs := rig.harness.logs.String()
	var reports []map[string]any
	for _, record := range warnLinesNaming(logs, sessionID) {
		if record["msg"] == failed {
			reports = append(reports, record)
		}
	}
	if len(reports) != 1 {
		t.Fatalf("%d WARN records report a failed hand-over of session %s, want exactly 1:\n%s", len(reports), sessionID, logs)
	}
	report := reports[0]
	if returned, ok := report["returned"].(float64); !ok || returned != 0 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 0: it reached the server with nothing at all:\n%v", sessionID, report["returned"], report)
	}
	failure, _ := report["error"].(string)
	if !strings.Contains(failure, "the relay of session") {
		t.Fatalf("the hand-over line of session %s names error %q, want it naming the relay's own naks, which failed:\n%v", sessionID, failure, report)
	}
	if !strings.Contains(failure, "could not be drained") {
		t.Fatalf("the hand-over line of session %s names error %q, want it naming the drain of its pull, which failed:\n%v", sessionID, failure, report)
	}
	if strings.Contains(logs, whole) {
		t.Fatalf("the run reported a whole hand-over as well, having reached the server with nothing at all:\n%s", logs)
	}
}

func TestARelayWhosePullFailedBeforeItFoundItsSessionGoneStillSaysItsHandOver(t *testing.T) {
	t.Parallel()
	clock := &stateClock{}
	url := testnats.URL(t)
	rig := relayRigOver(t, newSessionConsumerRigAt(t, relayRigClient(t, url), url, clock.Now, session.WithSessionTTL(2*session.GoneHorizon)),
		url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.receiptWait = 30 * time.Second
	rig.relays.setOwned(endlessTerm())
	sessionID := "ses_relay_failed_pull_gone_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.collect(t, 1, 5*time.Second), stored)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)

	rig.deps.consumers.close()
	const pullLost = "session relay lost its NATS connection to pull the session's consumer; it restarts at the ack floor once the connection is back"
	testwait.Eventually(t, "the relay of session "+sessionID+" to log "+pullLost, func() bool {
		return len(linesIn(rig.harness.logs.String(), pullLost, map[string]any{"session_id": sessionID})) > 0
	})
	clock.advance(3 * session.GoneHorizon)

	const failed = "session relay stopped; the session has no record, so nothing relays it and it gave the server back nothing, and the server did not confirm the end of its pull: the messages it held stand on the session's consumer, the relay that takes the session at its next registration restarts that consumer at the ack floor and sends each once more, and nobody is delivered them where a stop or a reap deleted that consumer with the record"
	awaitLogLine(t, rig, failed)
	logs := rig.harness.logs.String()
	var reports []map[string]any
	for _, record := range warnLinesNaming(logs, sessionID) {
		if record["msg"] == failed {
			reports = append(reports, record)
		}
	}
	if len(reports) != 1 {
		t.Fatalf("%d WARN records report the session-gone hand-over of session %s, want exactly 1: the run's lookup read the session gone and handed the kept pull over:\n%s", len(reports), sessionID, logs)
	}
	report := reports[0]
	if report["reason"] != "session_gone" {
		t.Fatalf("the hand-over line of session %s names reason %#v, want session_gone:\n%v", sessionID, report["reason"], report)
	}
	if returned, ok := report["returned"].(float64); !ok || returned != 0 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 0: it gives a session with no record nothing back:\n%v", sessionID, report["returned"], report)
	}
}

func TestARelayWhosePullEndedThenRestartedHandsOverOnlyWhatTheNewPullHeld(t *testing.T) {
	t.Parallel()
	rig := newRelayRigReceipt(t, relayPauseFirst, relayPauseMax, 30*time.Second)
	sessionID := "ses_relay_restart_handover_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.collect(t, 1, 5*time.Second), stored)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)

	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	const pullLost = "session relay lost its NATS connection to pull the session's consumer; it restarts at the ack floor once the connection is back"
	testwait.Eventually(t, "the relay of session "+sessionID+" to log "+pullLost, func() bool {
		return len(linesIn(rig.harness.logs.String(), pullLost, map[string]any{"session_id": sessionID})) > 0
	})
	requireFrames(t, standIn.collect(t, 1, 30*time.Second), stored)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)

	rig.relays.clearOwned(nil)

	const whole = "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait"
	awaitLogLine(t, rig, whole)
	logs := rig.harness.logs.String()
	reports := linesIn(logs, whole, map[string]any{"session_id": sessionID})
	if len(reports) != 1 {
		t.Fatalf("%d records report a hand-over of session %s, want exactly 1: the restart forgot the first pull's frame, so only the new pull is handed over:\n%s", len(reports), sessionID, logs)
	}
	if returned, ok := reports[0]["returned"].(float64); !ok || returned != 1 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 1:\n%v", sessionID, reports[0]["returned"], reports[0])
	}
}

func TestARelayWhosePullEndedWhileItsConnectionWasDownHandsOverWholeAfterTheReconnect(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hub := testnats.StartProxy(t, url)
	link := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{hub.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's main connection through its proxy: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newRelayRigUnownedOn(t, client, link.URL(), relayPauseFirst, relayPauseMax)
	t.Cleanup(func() {
		hub.Restore()
		link.Restore()
	})
	rig.relays.receiptWait = 10 * time.Minute
	sessionID := "ses_relay_pull_down_handover_" + id.New()
	waitingConsumer := make(chan struct{}, 1)
	waitingMain := make(chan struct{}, 1)
	rig.relays.beforeReconnectWait = func(id string) {
		if id != sessionID {
			return
		}
		logs := rig.harness.logs.String()
		fields := map[string]any{"session_id": sessionID}
		switch {
		case len(linesIn(logs, "session relay lost its NATS connection to read the session's interests; it restarts at the ack floor once the connection is back", fields)) > 0:
			select {
			case waitingMain <- struct{}{}:
			default:
			}
		case len(linesIn(logs, "session relay lost its NATS connection to detach the pull the restart keeps; it restarts at the ack floor once the connection is back", fields)) > 0:
			select {
			case waitingConsumer <- struct{}{}:
			default:
			}
		}
	}
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	agent := contracts.LegacyAgentSubject(sessionID)
	held, _ := rig.storeEvent(t, agent)
	last := listenerTestEnvelope(agent, "relay-test-"+id.New())
	last.Role = "relay-pull-down"
	if _, err := rig.harness.client.JS().Publish(agent, marshalListenerEnvelope(t, last)); err != nil {
		t.Fatalf("store the role message on %s: %v", agent, err)
	}
	leaveUnconfirmed(t, rig.consumers, sessionID, 2)
	standIn := startSessionStandIn(t, url, sessionID, answerReceived)
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	var released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	refused := errors.New("the row held the relay in its claim read and refused the read")
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		relayClaimRead: func(string) error {
			select {
			case reached <- struct{}{}:
			default:
			}
			<-release
			return refused
		},
	})
	rig.relays.setOwned(endlessTerm())
	rig.awaitFrameAnswered(t, standIn, held)
	testwait.Receive(t, fmt.Sprintf("the relay of session %s to reach the role message, the last of the 2 messages its pull request asks for", sessionID), reached)
	awaitAckState(t, rig.consumers, sessionID, 2, 0)

	consumerCall := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err := rig.deps.consumers.consumers.Info(ctx, sessionID)
		return err
	}
	hub.Cut()
	waitFor(t, "the listener's main connection to be down", func() bool { return !client.Connection().IsConnected() })
	link.Cut()
	waitFor(t, "the listener's session-consumer connection to start reconnecting", func() bool {
		return errors.Is(consumerCall(), bus.ErrRequestLostWithConnection)
	})
	letGo()
	const pullEnded = "session relay pull ended; restarting at the ack floor"
	var ended []map[string]any
	testwait.Eventually(t, "the relay of session "+sessionID+" to log "+pullEnded, func() bool {
		ended = linesIn(rig.harness.logs.String(), pullEnded, map[string]any{"session_id": sessionID})
		return len(ended) > 0
	})
	if failure, _ := ended[0]["error"].(string); !strings.Contains(failure, bus.ErrReconnecting.Error()) {
		t.Fatalf("the pull of session %s ended with error %q, want the publish of its next pull request refused while its connection reconnects (%q):\n%v", sessionID, failure, bus.ErrReconnecting, ended[0])
	}
	testwait.Receive(t, "the relay to wait for the session-consumer connection after its detach wait", waitingConsumer)
	if held := len(rig.relays.restarts); held != 0 {
		t.Fatalf("the relay holds %d restart turn(s) while waiting for the session-consumer connection, want 0", held)
	}
	testwait.Returns(t, "the session lock to be free while waiting for the session-consumer connection", func() {
		rig.deps.consumers.locks.lock(sessionID)()
	})
	link.Restore()
	waitFor(t, "the listener's session-consumer connection to reconnect", func() bool { return consumerCall() == nil })
	testwait.Receive(t, "the relay to wait for the main connection after its restart", waitingMain)
	if held := len(rig.relays.restarts); held != 0 {
		t.Fatalf("the relay holds %d restart turn(s) while waiting for the main connection, want 0", held)
	}
	testwait.Returns(t, "the session lock to be free before ownership is withdrawn", func() {
		rig.deps.consumers.locks.lock(sessionID)()
	})
	if client.Connection().IsConnected() {
		t.Fatal("the main connection is back while its proxy is cut, so a restart could have started the next pull")
	}
	rig.relays.clearOwned(nil)

	const whole = "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait"
	const failed = "session relay stopped; it could not give the server back every message it held, and each one it did not is delivered again only after the consumer's ack wait"
	var logs string
	testwait.Eventually(t, "the relay of session "+sessionID+" to write its hand-over line", func() bool {
		logs = rig.harness.logs.String()
		return len(linesIn(logs, whole, map[string]any{"session_id": sessionID}))+len(linesIn(logs, failed, map[string]any{"session_id": sessionID})) > 0
	})
	for _, record := range warnLinesNaming(logs, sessionID) {
		if record["msg"] == failed {
			t.Fatalf("the run of session %s wrote the failed hand-over line, want the whole one: it gave its frame back on the connection that came back:\n%v", sessionID, record)
		}
	}
	reports := linesIn(logs, whole, map[string]any{"session_id": sessionID})
	if len(reports) != 1 {
		t.Fatalf("%d records report a whole hand-over of session %s, want exactly 1:\n%s", len(reports), sessionID, logs)
	}
	if returned, ok := reports[0]["returned"].(float64); !ok || returned != 1 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 1, the frame the stand-in did not finish:\n%v", sessionID, reports[0]["returned"], reports[0])
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the restart holds its calls to sessionConsumerCallTimeout (5 s) and the server holds the old pull request for the 30 s a pull request lasts, both across the row's waits, and the row must store its second message within 15 s of the registration.
func TestARelayWhosePullLostWhileItsConnectionWasDownLeavesNoMessageToTheAckWait(t *testing.T) {
	url := testnats.URL(t)
	hub := testnats.StartProxy(t, url)
	link := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{hub.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's main connection through its proxy: %v", err)
	}
	t.Cleanup(client.Close)
	var consumersClient *bus.Client
	dial := []bus.ConnectOption{bus.WithStartCheck(func(c *bus.Client) error {
		consumersClient = c
		return nil
	})}
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, client, link.URL(), link.URL(), nil, dial), link.URL(), relayPauseFirst, relayPauseMax, nil)
	t.Cleanup(func() {
		hub.Restore()
		link.Restore()
	})
	observer, err := bus.ConnectSessionConsumers([]string{url}, 0, nil)
	if err != nil {
		t.Fatalf("connect the row's view of the session consumers: %v", err)
	}
	t.Cleanup(observer.Close)
	direct := testnats.Connect(t, url)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the row's connection: %v", err)
	}
	sessionID := "ses_relay_pull_lost_down_" + id.New()
	waiting := make(chan struct{}, 1)
	rig.relays.beforeReconnectWait = func(id string) {
		if id == sessionID {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}
	rig.relays.setOwned(endlessTerm())
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	registered := time.Now()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	first, firstSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.collect(t, 1, 10*time.Second), first)
	awaitAcked(t, observer, sessionID, firstSeq)
	kept, err := observer.Info(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}

	rowReads := "$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + ".$KV." + bus.InterestBucket + "." + sessionID
	reads := make(chan *natsgo.Subscription, 1)
	var faulted sync.Once
	rig.deps.consumers.consumers.SetInfoFault(func(string) error {
		faulted.Do(func() {
			sub, err := direct.SubscribeSync(rowReads)
			if err == nil {
				err = direct.Flush()
			}
			if err != nil {
				t.Errorf("watch the reads of the interest row of %s: %v", sessionID, err)
				sub = nil
			}
			hub.FreezeServerReplies()
			reads <- sub
		})
		return nil
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })

	conn := consumersClient.Connection()
	onDisconnect := conn.DisconnectErrHandler()
	held := make(chan struct{})
	var heldOnce sync.Once
	letDisconnectGo := func() { heldOnce.Do(func() { close(held) }) }
	t.Cleanup(letDisconnectGo)
	conn.SetDisconnectErrHandler(func(nc *natsgo.Conn, err error) {
		<-held
		onDisconnect(nc, err)
	})
	pullSubject := "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + fixedConsumerName(t, sessionID)
	var inbox string
	for _, request := range link.Traffic().PullRequests {
		if request.Subject == pullSubject {
			inbox = request.Inbox
		}
	}
	if inbox == "" {
		t.Fatalf("the proxy of the session-consumer connection read no pull request on %s", pullSubject)
	}
	if listed := testnats.Subscriptions(t, direct, inbox); len(listed) != 1 {
		t.Fatalf("the server lists %v on the inbox %s of the relay's pull, want its one subscription on the session-consumer connection", listed, inbox)
	}
	reconnects := conn.Stats().Reconnects
	link.Cut()
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("have nats.go reconnect the session-consumer connection: %v", err)
	}
	waitFor(t, "the session-consumer connection's reconnect count to move while its proxy is cut", func() bool {
		return conn.Stats().Reconnects > reconnects
	})
	if conn.IsConnected() {
		t.Fatal("the session-consumer connection is connected while its proxy is cut")
	}
	letDisconnectGo()
	const pullLost = "session relay lost its NATS connection to pull the session's consumer; it restarts at the ack floor once the connection is back"
	testwait.Eventually(t, "the relay of session "+sessionID+" to log "+pullLost, func() bool {
		return len(linesIn(rig.harness.logs.String(), pullLost, map[string]any{"session_id": sessionID})) > 0
	})
	testwait.Receive(t, "the relay to enter its reconnect wait after relayNATS returned", waiting)
	if held := len(rig.relays.restarts); held != 0 {
		t.Fatalf("the relay holds %d restart turn(s) while waiting for the session-consumer connection, want 0", held)
	}
	testnats.AwaitNoSubscription(t, direct, inbox)
	link.Restore()
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("have nats.go reconnect the session-consumer connection: %v", err)
	}

	var sub *natsgo.Subscription
	select {
	case sub = <-reads:
	case <-time.After(30 * time.Second):
		t.Fatalf("the restart of session %s did not read its consumer within 30s of the reconnect", sessionID)
	}
	if sub == nil {
		t.FailNow()
	}
	if _, err := sub.NextMsg(30 * time.Second); err != nil {
		t.Fatalf("the restart of session %s did not read its interest row after it read the consumer: %v", sessionID, err)
	}
	if took := time.Since(registered); took >= 15*time.Second {
		t.Fatalf("the row reached the store of the second message %s after the registration of session %s, at or past the 15 s heartbeat tick of its pull request: the server may have dropped that request during the cut, so this run cannot show the order it is about", took.Round(time.Millisecond), sessionID)
	}
	second := listenerTestEnvelope(agent, "relay-test-"+id.New())
	if _, err := js.Publish(agent, marshalListenerEnvelope(t, second), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store a message on %s: %v", agent, err)
	}
	waitFor(t, "the server to deliver the message on the old pull request or leave it for the next pull", func() bool {
		info, err := observer.Info(context.Background(), sessionID)
		return err == nil && (info.NumAckPending == 1 || (info.NumWaiting == 0 && info.NumPending == 1))
	})
	now, err := observer.Info(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if !now.Created.Equal(kept.Created) {
		t.Fatalf("the consumer of %s was created at %v, after the one the row read before the cut (%v): the restart did not keep it, so the row did not force the order it is about", sessionID, now.Created, kept.Created)
	}
	hub.Restore()

	select {
	case frame := <-standIn.frames:
		requireFrames(t, []relayedFrame{frame}, second)
	case <-time.After(15 * time.Second):
		t.Fatalf("session %s was not sent the message stored after the restart read its consumer within 15s: the restart had it delivered into the lost pull it then stopped, so it waits out bus.SessionConsumerAckWait (%s)", sessionID, bus.SessionConsumerAckWait)
	}
}

// A relay whose frame publish failed on its connection (bus.ErrReconnecting or
// nats.ErrConnectionClosed) before it lost its session still keeps its pull and its frames
// (relayRun.lost) and hands them over once the session goes: one hand-over line naming every frame
// given back, the unanswered frame sent before the failure and the failed frame itself, which
// publishFrame put in run.outstanding before it published. The row holds the relay on the second
// message's publish through sessionRelays.publish while it takes the listener's main connection
// off NATS, then fails that publish with bus.ErrReconnecting. The restart after it reads the
// session's interests on the main connection that is down, a read that answers the loss at once,
// unsent, so the relay waits for that connection holding neither the session's lock nor its
// restart turn (relayReconnected) and starts no next pull before the row takes the session away.
// Once the relay waits so, the row takes the session away, and the hand-over gives both frames
// back on the live session-consumer connection, each naked once. A run that forgot its frames at
// the failed publish held nothing once the session went: it wrote no hand-over line, and both
// messages waited out bus.SessionConsumerAckWait (60 s).
func TestARelayWhoseFramePublishFailedOnItsConnectionBeforeItLostTheSessionStillSaysItsHandOver(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hub := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{hub.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's main connection through its proxy: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)
	t.Cleanup(hub.Restore)
	rig.relays.receiptWait = 10 * time.Minute
	sessionID := "ses_relay_fp_conn_handover_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	first, firstSeq := rig.storeEvent(t, agent)
	_, secondSeq := rig.storeEvent(t, agent)

	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	var released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	realPublish := rig.relays.delivery.consumers.Publish
	var published atomic.Int32
	rig.relays.publish = func(ctx context.Context, msg *natsgo.Msg, bound bus.ConsumerBound) error {
		if msg.Subject == bus.DeliverSubject(sessionID) && published.Add(1) == 2 {
			select {
			case reached <- struct{}{}:
			default:
			}
			<-release
			return fmt.Errorf("bus: %w", bus.ErrReconnecting)
		}
		return realPublish(ctx, msg, bound)
	}

	waiting := make(chan struct{}, 1)
	rig.relays.beforeReconnectWait = func(id string) {
		if id == sessionID && strings.Contains(rig.harness.logs.String(), "session relay lost its NATS connection to read the session's interests") {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}
	rig.relays.setOwned(endlessTerm())
	frames := standIn.collect(t, 1, 10*time.Second)
	requireFrames(t, frames, first)
	standIn.reply(frames[0], bus.RelayReplyReceived)
	testwait.Receive(t, "the relay of session "+sessionID+" to reach its second frame's publish", reached)
	awaitAckState(t, rig.consumers, sessionID, 2, 0)

	hub.Cut()
	waitFor(t, "the listener's main connection to be down", func() bool { return !client.Connected() })
	letGo()

	const publishFailed = "session relay could not publish a frame; restarting at the ack floor"
	var failedLogs []map[string]any
	testwait.Eventually(t, "the relay of session "+sessionID+" to log "+publishFailed, func() bool {
		failedLogs = linesIn(rig.harness.logs.String(), publishFailed, map[string]any{"session_id": sessionID})
		return len(failedLogs) > 0
	})
	if failure, _ := failedLogs[0]["error"].(string); !strings.Contains(failure, bus.ErrReconnecting.Error()) {
		t.Fatalf("the frame publish of session %s failed with error %q, want %q:\n%v", sessionID, failure, bus.ErrReconnecting, failedLogs[0])
	}
	testwait.Receive(t, "the relay of session "+sessionID+" to wait for the main connection after its restart", waiting)
	if held := len(rig.relays.restarts); held != 0 {
		t.Fatalf("the relay holds %d restart turn(s) while it waits for the main connection, want 0", held)
	}
	if client.Connected() {
		t.Fatal("the main connection is back while its proxy is cut, so a restart could have started the next pull")
	}

	rig.relays.clearOwned(nil)

	whole, failed := relayHandOverLines(relayCancelTermEnded)
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the relay of session "+sessionID+" to log "+whole, func() bool {
		return strings.Contains(rig.harness.logs.String(), whole)
	})
	logs := rig.harness.logs.String()
	for _, record := range warnLinesNaming(logs, sessionID) {
		if record["msg"] == failed {
			t.Fatalf("the run of session %s wrote the failed hand-over line, want the whole one:\n%v", sessionID, record)
		}
	}
	reports := linesIn(logs, whole, map[string]any{"session_id": sessionID})
	if len(reports) != 1 {
		t.Fatalf("%d records report a whole hand-over of session %s, want exactly 1:\n%s", len(reports), sessionID, logs)
	}
	if returned, ok := reports[0]["returned"].(float64); !ok || returned != 2 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 2 (the unanswered frame and the frame whose publish failed):\n%v", sessionID, reports[0]["returned"], reports[0])
	}
	nextPull, err := rig.consumers.Pull(context.Background(), sessionID, fixedConsumerName(t, sessionID), nil)
	if err != nil {
		t.Fatalf("pull the consumer of %s after hand-over: %v", sessionID, err)
	}
	defer nextPull.Stop()
	gotSeqs := make([]uint64, 0, 2)
	for range 2 {
		pullCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		msg, err := nextPull.Next(pullCtx)
		cancel()
		if err != nil {
			t.Fatalf("read returned message %d of %s: %v", len(gotSeqs)+1, sessionID, err)
		}
		if msg.Delivered != 2 {
			t.Fatalf("returned message seq %d of %s has delivery count %d, want 2 (naked once by hand-over)", msg.StreamSeq, sessionID, msg.Delivered)
		}
		gotSeqs = append(gotSeqs, msg.StreamSeq)
	}
	slices.Sort(gotSeqs)
	if wantSeqs := []uint64{firstSeq, secondSeq}; !slices.Equal(gotSeqs, wantSeqs) {
		t.Fatalf("returned messages of %s carry seqs %v, want %v", sessionID, gotSeqs, wantSeqs)
	}
}

// A relay whose pull ends at its term's bound while its session-consumer connection is down, and
// which loses its session once that connection is back, says its hand-over was whole. When the
// term's bound ends a pull whose connection is down, the relay does not detach it: it keeps it
// subscribed for the restart's or the hand-over's detach (relayNATS), here the hand-over's, on the
// connection that came back. A run that detached it while the connection was down would wait out
// the drain (bus.SessionPull.Detach), keep the drain's failure, and write the failed hand-over line
// although it gave its frame back.
// The row forces that order. The term's context stays live, and its bound (untilLoss) stays a
// minute away until the row runs it out, once the run waits in its pull for its next message and
// just before it cuts the session-consumer link: the pull waits with that minute armed, the cut
// wakes it (nats.go's report of the drop), and each pass of the pull reads its bound before its
// connection (bus.SessionPull.take), so the bound, not the drop, ends it
// (bus.ErrSessionConsumerBound) with its connection down. The link stays cut until the run waits in
// its term poll, which it reaches only once a detach where the bound ended the pull has returned.
// Only then does the link come back, and once the connection has reconnected the row ends the
// term.
func TestARelayWhosePullEndedAtItsBoundWhileItsConnectionWasDownHandsOverWholeAfterTheReconnect(t *testing.T) {
	// Not parallel: it reads every goroutine's trace to see the run wait in its term poll
	url := testnats.URL(t)
	link := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's main connection: %v", err)
	}
	t.Cleanup(client.Close)
	var consumersClient *bus.Client
	dial := []bus.ConnectOption{bus.WithStartCheck(func(c *bus.Client) error {
		consumersClient = c
		return nil
	})}
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, client, link.URL(), link.URL(), nil, dial), link.URL(), relayPauseFirst, relayPauseMax, nil)
	t.Cleanup(link.Restore)
	observer, err := bus.ConnectSessionConsumers([]string{url}, 0, nil)
	if err != nil {
		t.Fatalf("connect the row's view of the session consumers: %v", err)
	}
	t.Cleanup(observer.Close)
	rig.relays.receiptWait = 10 * time.Minute
	sessionID := "ses_relay_bound_down_handover_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, agent)

	termCtx, cancelTerm := context.WithCancel(context.Background())
	t.Cleanup(cancelTerm)
	var boundOver atomic.Bool
	rig.relays.setOwned(&relayTerm{
		ctx: termCtx,
		untilLoss: func() time.Duration {
			if boundOver.Load() {
				return 0
			}
			return time.Minute
		},
		handedOver: func() time.Duration { return time.Minute },
	})
	frames := standIn.collect(t, 1, 10*time.Second)
	requireFrames(t, frames, stored)
	standIn.reply(frames[0], bus.RelayReplyReceived)
	awaitAckState(t, observer, sessionID, 1, 0)

	testwait.Until(t, "the relay of session "+sessionID+" to wait in its pull for its next message", func() (string, bool) {
		if !relayPullWaits() {
			return "no relay waits in its pull", false
		}
		return "the relay waits in its pull", true
	})
	conn := consumersClient.Connection()
	boundOver.Store(true)
	link.Cut()
	waitFor(t, "the listener's session-consumer connection to be disconnected", func() bool {
		return !conn.IsConnected()
	})
	testwait.Until(t, "the relay of session "+sessionID+" to wait in its term poll", func() (string, bool) {
		if !relayInTermPoll() {
			return "no relay waits in its term poll", false
		}
		return "the relay waits in its term poll", true
	})

	link.Restore()
	consumerCall := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err := rig.deps.consumers.consumers.Info(ctx, sessionID)
		return err
	}
	waitFor(t, "the listener's session-consumer connection to reconnect", func() bool { return consumerCall() == nil })
	rig.relays.clearOwned(nil)

	whole, failed := relayHandOverLines(relayCancelTermEnded)
	var logs string
	testwait.Eventually(t, "the relay of session "+sessionID+" to write its hand-over line", func() bool {
		logs = rig.harness.logs.String()
		return len(linesIn(logs, whole, map[string]any{"session_id": sessionID}))+len(linesIn(logs, failed, map[string]any{"session_id": sessionID})) > 0
	})
	for _, record := range warnLinesNaming(logs, sessionID) {
		if record["msg"] == failed {
			t.Fatalf("the run of session %s wrote the failed hand-over line, want the whole one: it gave its frame back on the connection that came back:\n%v", sessionID, record)
		}
	}
	reports := linesIn(logs, whole, map[string]any{"session_id": sessionID})
	if len(reports) != 1 {
		t.Fatalf("%d records report a whole hand-over of session %s, want exactly 1:\n%s", len(reports), sessionID, logs)
	}
	if returned, ok := reports[0]["returned"].(float64); !ok || returned != 1 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 1, the frame the stand-in took with a receipt and never settled:\n%v", sessionID, reports[0]["returned"], reports[0])
	}
}

// A relay whose own lookup finds the term ended before the loop cancels it settles its frames
// before it hands them over, as a run the term's end cancelled does (endFrames,
// settleStoppedFrames): a frame the session answers done inside relaySettleGrace is acked and not
// naked, and no in-doubt line names it. The run holds a pull the reconnect of its connection ended,
// with the frame that pull published (relayRun.lost). The row holds the relay loop in its lookup of
// another session (relayLoopGate), so the loop cancels no run, and holds the run's restart after
// the lost pull in its read of the session's row; it ends the term there (clearOwned), with the
// run's context still live. The restart then finds no current term (termContext), the run waits
// out its retry, and its own lookup reads the term ended (sessionRelays.wanted) and hands the kept
// pull over (sessionRelays.relay). The session answers done once the run is settling, which only
// the goroutines' stacks show (relaySettling), or once a run that settles nothing has written its
// hand-over line, so the done always comes after the hand-over began. A run that settled only once
// its context was cancelled forgot the frame at its own lookup and naked it at once: its hand-over
// line counted 1 returned, the done found no frame to ack, and the session's next holder was sent
// the message again.
func TestARelayThatFindsTheTermEndedByItsOwnLookupSettlesItsFramesBeforeItHandsThemOver(t *testing.T) {
	// Not parallel: it reads every goroutine's stack to see the run settle (relaySettling), and the
	gate := &relayLoopGate{held: make(chan struct{}, 1)}
	url := testnats.URL(t)
	rig := relayRigOver(t, newSessionConsumerRigOn(t, relayRigClient(t, url), url, session.WithSessionClock(gate.now)), url, relayPauseFirst, relayPauseMax, nil)
	t.Cleanup(gate.open)
	rig.relays.receiptWait = 30 * time.Second
	var armed atomic.Bool
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	var released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	rig.deps.consumers.afterStoredRowRead = func() {
		if armed.CompareAndSwap(true, false) {
			reached <- struct{}{}
			<-release
		}
	}
	rig.relays.setOwned(endlessTerm())
	sessionID := "ses_relay_lookup_term_ended_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.collect(t, 1, 5*time.Second)
	requireFrames(t, frames, stored)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)

	gate.shut()
	rig.relays.enqueue("ses_relay_lookup_term_ended_held_loop_"+id.New(), relayCheck, 0, relayConsumerFloor{})
	testwait.Receive(t, "the relay loop to read the session cache's clock in its lookup of a session", gate.held)

	armed.Store(true)
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	testwait.Receive(t, "the relay's restart after its lost pull to read the session's row", reached)
	rig.relays.clearOwned(nil)
	letGo()

	whole, failed := relayHandOverLines(relayCancelTermEnded)
	handOvers := func() []map[string]any {
		logs := rig.harness.logs.String()
		return append(linesIn(logs, whole, map[string]any{"session_id": sessionID}), linesIn(logs, failed, map[string]any{"session_id": sessionID})...)
	}
	testwait.Until(t, "the relay of session "+sessionID+" to settle its frame or hand it over", func() (string, bool) {
		if len(handOvers()) > 0 {
			return "the run wrote its hand-over line", true
		}
		if relaySettling() {
			return "the run settles its frame", true
		}
		return "the run neither settles nor wrote its hand-over line", false
	})
	standIn.reply(frames[0], bus.RelayReplyDone)
	testwait.Eventually(t, "the relay of session "+sessionID+" to write its hand-over line", func() bool {
		return len(handOvers()) > 0
	})
	gate.open()

	logs := rig.harness.logs.String()
	reports := handOvers()
	if len(reports) != 1 || reports[0]["msg"] != whole {
		t.Fatalf("%d records report a hand-over of session %s, want exactly 1, the whole one:\n%s", len(reports), sessionID, logs)
	}
	report := reports[0]
	if report["reason"] != relayCancelTermEnded.String() {
		t.Fatalf("the hand-over line of session %s names reason %#v, want %s:\n%v", sessionID, report["reason"], relayCancelTermEnded, report)
	}
	if returned, ok := report["returned"].(float64); !ok || returned != 0 {
		t.Fatalf("the hand-over line of session %s counts returned %#v, want the number 0: the session answered the frame done inside the settle grace, so the run acks it and naks nothing, where a run that forgot the frame at its own lookup naked it at once:\n%v", sessionID, report["returned"], report)
	}
	if inDoubt := linesIn(logs, relayFrameInDoubtLine, map[string]any{"session_id": sessionID, "event_id": stored.EventID}); len(inDoubt) != 0 {
		t.Fatalf("the relay of session %s logged the frame the session answered done inside the settle grace in doubt:\n%v", sessionID, inDoubt)
	}
	awaitAcked(t, rig.consumers, sessionID, seq)
}

type relayLoopGate struct {
	mu     sync.Mutex
	closed chan struct{}
	held   chan struct{}
}

func (g *relayLoopGate) now() time.Time {
	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	if closed != nil {
		header := fmt.Sprintf("goroutine %d [", goroutinetest.ID())
		var own string
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, header) {
				own = trace
				break
			}
		}
		if strings.Contains(own, relayMethodFrame("wanted")) && strings.Contains(own, relayMethodFrame("loop")) {
			select {
			case g.held <- struct{}{}:
			default:
			}
			<-closed
		}
	}
	return time.Now()
}

func (g *relayLoopGate) shut() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed == nil {
		g.closed = make(chan struct{})
	}
}

func (g *relayLoopGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed != nil {
		close(g.closed)
		g.closed = nil
	}
}

func relaySettling() bool {
	return slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
		return strings.Contains(trace, relayMethodFrame("settleStoppedFrames"))
	})
}

func relayInTermPoll() bool {
	caller := relayMethodFrame("pastTerm")
	return slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
		lines := strings.Split(trace, "\n")
		for i := 0; i+2 < len(lines); i++ {
			if strings.Contains(lines[i], ".realClock.Sleep(") && strings.Contains(lines[i+2], caller) {
				return true
			}
		}
		return false
	})
}

func relayPullWaits() bool {
	run := relayMethodFrame("relayNATS")
	return slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
		lines := strings.Split(trace, "\n")
		if !strings.Contains(lines[0], "[select") || !strings.Contains(trace, run) {
			return false
		}
		for i := 1; i < len(lines); i += 2 {
			if !strings.HasPrefix(lines[i], "runtime.") {
				return strings.Contains(lines[i], ".(*SessionPull).take(")
			}
		}
		return false
	})
}

func relayMethodFrame(method string) string {
	return "(*sessionRelays)." + method + "("
}

func TestSessionConsumerRelayLosingItsSessionReturnsEveryMessageItHoldsInStreamOrder(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigUnownedOnFakeClock(t)
	sessionID := "ses_relay_lost_many_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	const held = 200
	agent := contracts.LegacyAgentSubject(sessionID)
	items := make([]contracts.Envelope, 0, held)
	stored := make([]uint64, 0, held)
	for range held {
		item, seq := rig.storeEvent(t, agent)
		items = append(items, item)
		stored = append(stored, seq)
	}
	leaveUnconfirmed(t, rig.consumers, sessionID, held)
	rig.relays.setOwned(endlessTerm())
	frames := standIn.receive(t, held)
	requireFrames(t, frames, items...)
	delays := recordRelayNaks(t, rig, frames)
	awaitAckState(t, rig.consumers, sessionID, held, 0)

	ctx := testwait.Context(t)
	pull := openNextOwnerPull(t, rig.consumers, sessionID)
	defer pull.Stop()
	rig.relays.clearOwned(nil)

	requireWholeRelayHandOver(t, rig, sessionID, held)
	requireImmediateRelayNaks(t, delays, len(frames))
	back := make([]uint64, 0, held)
	seen := make(map[uint64]bool, held)
	for range held {
		msg, err := pull.Next(ctx)
		if err != nil {
			t.Fatalf("the session's next owner was delivered %d of the %d messages the cancelled relay held, then: %v; the rest were left to wait out bus.SessionConsumerAckWait (%s)",
				len(back), held, err, bus.SessionConsumerAckWait)
		}
		if msg.Delivered != 3 {
			t.Fatalf("seq %d came back as delivery %d, want its third, after the ended listener's and the relay's: a fourth is the relay naking it into the pull it was giving up, whose release naked it once more",
				msg.StreamSeq, msg.Delivered)
		}
		if seen[msg.StreamSeq] {
			t.Fatalf("seq %d came back twice, want each of the %d messages the relay held exactly once", msg.StreamSeq, held)
		}
		seen[msg.StreamSeq] = true
		back = append(back, msg.StreamSeq)
	}
	if !slices.Equal(back, stored) {
		at := 0
		for at < len(back) && back[at] == stored[at] {
			at++
		}
		t.Fatalf("the messages came back out of stream order: number %d was seq %d, want %d; the whole order was %v",
			at, back[at], stored[at], back)
	}
}

func TestATermThatComesBackRestartsASessionOnlyOnceItsStoppedRunHandedBack(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigUnownedOnFakeClock(t)
	rig.relays.beforeOwnershipDrain = rig.relays.pruneStopped
	sessionID := "ses_relay_term_back_" + id.New()
	handingBack, release := make(chan struct{}), make(chan struct{})
	var began sync.Once
	rig.relays.handOverBegins = func(handed string, reason relayCancelReason) {
		if handed == sessionID && reason == relayCancelTermEnded {
			began.Do(func() { close(handingBack) })
			<-release
		}
	}
	var released sync.Once
	t.Cleanup(func() { released.Do(func() { close(release) }) })
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	const held = 4
	agent := contracts.LegacyAgentSubject(sessionID)
	items := make([]contracts.Envelope, 0, held)
	for range held {
		item, _ := rig.storeEvent(t, agent)
		items = append(items, item)
	}
	leaveUnconfirmed(t, rig.consumers, sessionID, held)
	rig.relays.setOwned(endlessTerm())
	requireFrames(t, standIn.receive(t, held), items...)
	awaitAckState(t, rig.consumers, sessionID, held, 0)

	rig.relays.clearOwned(nil)
	testwait.Receive(t, "the stopped run of "+sessionID+" to begin its hand-over", handingBack)
	rig.relays.setOwned(endlessTerm())
	testwait.Quiet(t, "session frames", standIn.frames, 2*time.Second,
		"the old run's hand-over is held outside the relay clock; a premature restart would send a frame over NATS before that gate opens")
	released.Do(func() { close(release) })

	var again []relayedFrame
	for quiet := time.NewTimer(3 * time.Second); ; {
		select {
		case frame := <-standIn.frames:
			again = append(again, frame)
			quiet.Reset(3 * time.Second)
			continue
		case <-quiet.C:
		}
		break
	}
	sent := make([]string, len(again))
	for index, frame := range again {
		sent[index] = fmt.Sprintf("seq %d delivery %s", frame.seq, frame.msg.Header.Get(bus.RelayHeaderDelivered))
	}
	if len(again) != held {
		t.Fatalf("the new term sent %s %d frames, want each of its %d messages once: %v", sessionID, len(again), held, sent)
	}
	requireFrames(t, again, items...)
	for _, frame := range again {
		if delivered := frame.msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
			t.Fatalf("the new term sent seq %d as delivery %s, want its first from the consumer it created again: %v", frame.seq, delivered, sent)
		}
	}
	t.Run("the loop tick forgets returned runs but keeps unfinished handovers and those that left a request", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(relayCancelListenerStopping)
			returned, handingBack := &relayRun{done: make(chan struct{})}, &relayRun{done: make(chan struct{})}
			leftRequest := &relayRun{done: returned.done, requestLeft: time.Now().Add(relayPruneInterval + relayPruneInterval/2)}
			close(returned.done)
			relays := &sessionRelays{
				ctx:      ctx,
				delivery: &sessionDelivery{},
				sessions: rig.harness.sessions,
				loopDone: make(chan struct{}),
				wake:     make(chan struct{}, 1),
				stopped: map[string]*relayRun{
					"ses_returned":     returned,
					"ses_handing_back": handingBack,
					"ses_left_request": leftRequest,
				},
			}
			stoppedRuns := func() map[string]*relayRun {
				synctest.Wait()
				stopped := maps.Clone(relays.stopped)
				relays.wake <- struct{}{}
				synctest.Wait()
				return stopped
			}
			go relays.loop()
			synctest.Wait()
			<-time.After(relayPruneInterval - time.Nanosecond)
			if stopped := stoppedRuns(); len(stopped) != 3 {
				t.Fatalf("before its prune tick the loop retained %d stopped runs, want all three", len(stopped))
			}
			<-time.After(time.Nanosecond)
			stopped := stoppedRuns()
			if _, kept := stopped["ses_returned"]; kept {
				t.Fatal("the loop's prune tick retained a returned run")
			}
			if stopped["ses_handing_back"] != handingBack || stopped["ses_left_request"] != leftRequest || len(stopped) != 2 {
				t.Fatalf("the loop's prune tick retained %d runs, want the unfinished handover and the run whose request can still wait", len(stopped))
			}
			close(handingBack.done)
			<-time.After(relayPruneInterval)
			if stopped := stoppedRuns(); len(stopped) != 0 {
				t.Fatalf("the next prune tick retained %d runs after every handover returned and the left request's time ended", len(stopped))
			}
			cancel(relayCancelListenerStopping)
			<-relays.loopDone
		})
	})
}

func holdReplies(t *testing.T, rig *relayRig, passing int32) (arrived, reading <-chan struct{}, letGo func()) {
	t.Helper()
	first, waiting, let := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var arriving, reached, letting sync.Once
	var passed atomic.Int32
	rig.relays.beforeReply = func() {
		if passed.Add(1) <= passing {
			return
		}
		arriving.Do(func() { close(first) })
		<-let
	}
	rig.relays.delivery.consumers.SetReadObserver(func() { reached.Do(func() { close(waiting) }) })
	letGo = func() { letting.Do(func() { close(let) }) }
	t.Cleanup(letGo)
	return first, waiting, letGo
}

func TestARelayReadsAnAnswerHeldUnreadBeforeItPausesOnTheReceiptWait(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigOnFakeClock(t)
	sessionID := "ses_relay_unread_wait_" + id.New()
	arrived, reading, letGo := holdReplies(t, rig, 0)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	now := fake.Now()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), item)
	testwait.Receive(t, "the session's answer to reach the listener's reply handler", arrived)
	fake.AwaitArmedAt(t, "the pull's receipt deadline", now.Add(relayReceiptWait))
	fake.Advance(relayReceiptWait)
	testwait.Receive(t, "the relay, past its receipt wait, to read the replies its connection holds", reading)
	letGo()

	awaitAckState(t, rig.consumers, sessionID, 0, seq)
	if cause := relayCopyCause(rig.harness.logs.String(), sessionID); cause != "" {
		t.Fatalf("the relay logged %q for a frame whose answer it held unread", cause)
	}
	fake.Advance(relayPauseFirst)
	standIn.none(t, 2*time.Second)
}

func TestARelayReadsAnAnswerHeldUnreadBeforeItHandsItsFramesBack(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	sessionID := "ses_relay_unread_handback_" + id.New()
	arrived, reading, letGo := holdReplies(t, rig, 0)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), item)
	testwait.Receive(t, "the session's answer to reach the listener's reply handler", arrived)
	rig.relays.clearOwned(nil)
	testwait.Receive(t, "the relay's hand-over to read the replies its connection holds", reading)
	letGo()

	awaitLogLine(t, rig, "session relay stopped;")
	if record := handOverLineNaming(t, rig.harness.logs.String(), sessionID); record["returned"] != float64(0) {
		t.Fatalf("the relay handed back a frame whose answer it held unread: %v", record)
	}
	awaitAckState(t, rig.consumers, sessionID, 0, seq)
	rig.relays.setOwned(endlessTerm())
	standIn.none(t, 3*time.Second)
}

// A relay whose process went unscheduled after the oldest frame it has unanswered went out does not
// count that stretch against the frame's receipt wait: a publish only buffers, so the frame may
// have reached the session only once the process ran again. It gives its unanswered frames a full
// receipt wait from then instead of pausing, and pauses when that one passes too. The row marks
// the stretch on the relay's stall watch (relayStallWatch.gapEnd) once the frame went out; the
// control, which marks none, pauses at the first receipt wait.
func TestARelayDoesNotCountItsProcessStallAgainstTheReceiptWait(t *testing.T) {
	t.Parallel()
	for _, stalled := range []bool{true, false} {
		rig, fake := newRelayRigOnFakeClock(t)
		sessionID := fmt.Sprintf("ses_relay_stalled_%t_%s", stalled, id.New())
		standIn := startSessionStandIn(t, rig.url, sessionID, nil)
		now := fake.Now()
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		requireFrames(t, standIn.receive(t, 1), item)
		fake.AwaitArmedAt(t, "the frame's receipt deadline", now.Add(relayReceiptWait))
		if stalled {
			rig.relays.stalls.gapEnd.Store(int64(rig.relays.stalls.now()))
		}
		fake.Set(now.Add(relayReceiptWait))
		if !stalled {
			awaitLogLine(t, rig, relayPausedPrefix)
			continue
		}
		fake.AwaitArmedAt(t, "a full receipt wait from the end of the stall", now.Add(2*relayReceiptWait))
		if cause := relayCopyCause(rig.harness.logs.String(), sessionID); cause != "" {
			t.Fatalf("the relay logged %q at a receipt wait its process's stall took up", cause)
		}
		fake.Set(now.Add(2 * relayReceiptWait))
		awaitLogLine(t, rig, relayPausedPrefix)
	}
}

func requireWholeRelayHandOver(t *testing.T, rig *relayRig, sessionID string, count int) {
	t.Helper()
	awaitLogLine(t, rig, "session relay stopped;")
	record := handOverLineNaming(t, rig.harness.logs.String(), sessionID)
	if record["level"] != "INFO" || record["returned"] != float64(count) {
		t.Fatalf("the relay did not give back all %d held messages at hand-over: %v", count, record)
	}
}

func openNextOwnerPull(t *testing.T, consumers *bus.SessionConsumers, sessionID string) *bus.SessionPull {
	t.Helper()
	ctx := testwait.Context(t)
	before, err := consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s before its next owner pulls it: %v", sessionID, err)
	}
	pull, err := consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID), nil, bus.PullRequeued(bus.SessionConsumerMaxAckPending))
	if err != nil {
		t.Fatalf("pull the session's consumer as its next owner: %v", err)
	}
	last := fmt.Sprintf("NumWaiting %d before the pull", before.NumWaiting)
	testwait.Until(t, fmt.Sprintf("the server to report the next owner's pull request on the consumer of %s waiting beside the %d waiting before it", sessionID, before.NumWaiting), func() (string, bool) {
		info, err := consumers.Info(ctx, sessionID)
		if err != nil {
			if testwait.PastGiveUp(ctx) {
				return fmt.Sprintf("%s; the next read of the consumer had no answer by the give-up: %v", last, err), false
			}
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		last = fmt.Sprintf("NumWaiting %d", info.NumWaiting)
		return last, info.NumWaiting == before.NumWaiting+1
	})
	return pull
}

const framesAtOneInstant = 16

func holdFramesAtOneInstant(t *testing.T, rig *relayRig, fake *clocktest.Fake, sessionID string) (*sessionStandIn, []uint64) {
	t.Helper()
	if rig.relays.owned.Load() {
		t.Fatalf("the rig holds its machine's durable binding before %s registers, want it unowned (newRelayRigUnownedOnFakeClock)", sessionID)
	}
	now := fake.Now()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	items := make([]contracts.Envelope, 0, framesAtOneInstant)
	stored := make([]uint64, 0, framesAtOneInstant)
	for range framesAtOneInstant {
		item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		items = append(items, item)
		stored = append(stored, seq)
	}
	leaveUnconfirmed(t, rig.consumers, sessionID, framesAtOneInstant)
	rig.relays.setOwned(endlessTerm())
	frames := standIn.receive(t, framesAtOneInstant)
	requireFrames(t, frames, items...)
	for _, sent := range frames {
		withHeldRelayFrame(t, rig, sent, func(frame *relayFrame) {
			if !frame.sentAt.Equal(now) {
				t.Fatalf("seq %d was stamped %s, want the same fake time as every frame: %s", sent.seq, frame.sentAt, now)
			}
			if len(frame.run.resume) != 0 {
				t.Fatalf("the run that sent seq %d holds a wake, which would restart it at the ack floor at its next failed pull whatever the clock reads", sent.seq)
			}
		})
	}
	fake.AwaitArmedAt(t, "the pull's receipt deadline", now.Add(relayReceiptWait))
	return standIn, stored
}

func TestAHandOverReturnsFramesSentAtTheSameInstantInStreamOrder(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	sessionID := "ses_relay_tied_" + id.New()
	_, stored := holdFramesAtOneInstant(t, rig, fake, sessionID)

	ctx := testwait.Context(t)
	pull := openNextOwnerPull(t, rig.consumers, sessionID)
	defer pull.Stop()
	rig.relays.clearOwned(nil)
	for i, want := range stored {
		msg, err := pull.Next(ctx)
		if err != nil {
			t.Fatalf("pull returned %d of %d frames after hand-over: %v", i, framesAtOneInstant, err)
		}
		if msg.StreamSeq != want {
			t.Fatalf("frames stamped at the same instant came back out of stream order: frame %d was seq %d, want %d", i+1, msg.StreamSeq, want)
		}
		if msg.Delivered != 3 {
			t.Fatalf("seq %d came back as delivery %d, want its third, after the ended listener's and the relay's", msg.StreamSeq, msg.Delivered)
		}
	}
}

func TestSessionConsumerOwnershipMovesWithTheSessionToOneRelayer(t *testing.T) {
	t.Parallel()
	binary := heldRequestWaitListenerBinary(t)
	uri := testnats.URL(t)
	first := startListenerProcess(t, binary, uri, "relay-first")
	second := startListenerProcess(t, binary, uri, "relay-second")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the first listener's output:\n%s\nthe second listener's output:\n%s", first.Output.String(), second.Output.String())
		}
	})
	first.waitHealthy(t)
	second.waitHealthy(t)
	sessionID := "ses_moved_relay_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, uri, sessionID, answerDone)
	consumers := observeConsumers(t, uri)
	publisher := connectPublisher(t, uri)
	publishEach := func(label string) []contracts.Envelope {
		var items []contracts.Envelope
		for i := range 3 {
			item := newEnvelope("agent", agent, fmt.Sprintf("%s %d", label, i))
			publish(t, publisher, item)
			items = append(items, item)
		}
		return items
	}

	postListener(t, first.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
	before := publishEach("through the first")
	beforeFrames := standIn.receive(t, 3)
	requireFrames(t, beforeFrames, before...)
	awaitAcked(t, consumers, sessionID, beforeFrames[2].seq)

	postListener(t, second.port, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
	first.awaitSessionMachine(t, sessionID, "relay-second")
	first.WaitForOutput(t,
		`"msg":"session relay stopped; the session is no longer this listener's to relay, so it gave the server back nothing: the relay that takes the session next restarts its consumer at the ack floor and sends each message this run held once more"`,
		`"relay_machine_id":"relay-first"`,
		`"session_id":"`+sessionID+`"`)
	after := publishEach("through the second")
	afterFrames := standIn.receive(t, 3)
	requireFrames(t, afterFrames, after...)
	marker := standIn.noneThroughPublishedMarker(t, publisher, agent, "after the hand-over")
	if got := marker.listener(); got != afterFrames[0].listener() {
		t.Fatalf("the marker came from %s, want the second listener %s", got, afterFrames[0].listener())
	}

	byListener := map[string][]string{}
	for _, frame := range append(beforeFrames, afterFrames...) {
		byListener[frame.listener()] = append(byListener[frame.listener()], frame.item.PayloadSummary)
	}
	firstInbox, secondInbox := beforeFrames[0].listener(), afterFrames[0].listener()
	if firstInbox == secondInbox || len(byListener) != 2 || len(byListener[firstInbox]) != 3 || len(byListener[secondInbox]) != 3 {
		t.Fatalf("frames per relaying listener %v, want three from the first and the next three from the second", byListener)
	}
}

func observeConsumers(t *testing.T, uri string) *bus.SessionConsumers {
	t.Helper()
	consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil, answeredRequests(t))
	if err != nil {
		t.Fatalf("connect the test's view of the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	return consumers
}

func bindTestDurable(t *testing.T, rig *relayRig, name, subject string) {
	t.Helper()
	config := natsgo.ConsumerConfig{
		Durable:        name,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubject:  subject,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        consumerAckWait,
		MaxAckPending:  consumerMaxAckPending,
		MaxDeliver:     -1,
	}
	if _, err := rig.harness.client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the listener's durable: %v", err)
	}
	subscription, err := rig.harness.client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: name, FilterSubject: subject}, uncancelled(jetStreamDeliveryHandler(rig.harness.config)))
	if err != nil {
		t.Fatalf("bind the listener's durable: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
}

func keepTheDurableReading(t *testing.T, rig *relayRig, topic string) string {
	t.Helper()
	sessionID := "ses_durable_reader_" + id.New()
	if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
		t.Fatalf("register the interest of %s: %v", sessionID, err)
	}
	return sessionID
}

func awaitFanoutFinished(t *testing.T, rig *relayRig, durable string, seq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	last := "no read of the durable answered"
	testwait.Until(t, fmt.Sprintf("the durable %s to have acked through %d with no pending acks", durable, seq), func() (string, bool) {
		info, err := rig.harness.client.JS().ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
		if err != nil {
			if testwait.PastGiveUp(ctx) {
				return fmt.Sprintf("%s; the next read of the durable had no answer by the give-up: %v", last, err), false
			}
			t.Fatalf("read the durable %s: %v", durable, err)
		}
		last = fmt.Sprintf("%d pending ack, ack floor %d", info.NumAckPending, info.AckFloor.Stream)
		return last, info.NumAckPending == 0 && info.AckFloor.Stream >= seq
	})
}

func deliveryExceptionsFor(t *testing.T, client *bus.Client, exceptions <-chan *natsgo.Msg, topic, sessionID string) []string {
	t.Helper()
	var reasons []string
	for _, envelope := range exceptionFramesThroughMarker(t, client, exceptions, topic) {
		var payload listenerwire.RoleLaneException
		if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
			t.Fatalf("decode the exception payload on %s: %v", envelope.Topic, err)
		}
		if payload.RecipientSession == sessionID {
			reasons = append(reasons, payload.Reason)
		}
	}
	return reasons
}

func awaitLogLine(t *testing.T, rig *relayRig, line string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener to log %q", line), func() (string, bool) {
		logs := strings.TrimRight(rig.harness.logs.String(), "\n")
		if logs == "" {
			return "no lines logged", false
		}
		last := logs[strings.LastIndexByte(logs, '\n')+1:]
		return fmt.Sprintf("%d lines logged, last: %s", strings.Count(logs, "\n")+1, last), strings.Contains(logs, line)
	})
}

func grantConfigBeforeSessionConsumers(public string) string {
	quoted := make([]string, 0, len(listenerGrantBeforeSessionConsumers()))
	for _, subject := range listenerGrantBeforeSessionConsumers() {
		quoted = append(quoted, strconv.Quote(subject))
	}
	return fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ { nkey: %q, permissions: { publish: { allow: [%s] } } } ]\n}\n",
		public, strings.Join(quoted, ", "))
}

func TestSessionConsumerWithoutTheGrantProbesItOncePerTenMinutes(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	server, uri := testnats.StartConfig(t, grantConfigBeforeSessionConsumers(public), []string{"-DV", "-js"}, false)
	credential := bus.WithEnvironment(testnats.SeedOnly(seed))
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), credential)
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	opts := []bus.ConnectOption{credential}
	rig := newSessionConsumerRigWithConnections(t, client, uri, uri, opts, opts)
	delivery := rig.deps.consumers
	fake := clocktest.New(time.Unix(0, 0))
	delivery.now = fake.Now
	register := func(i int) {
		refusal := rig.refusedSubscribe(t, consumerRegistration(fmt.Sprintf("ses_no_grant_%d", i), "e"))
		refusal.requireRefused(t, http.StatusServiceUnavailable, "no_grant")
	}
	requireRefusedCalls := func(want int) {
		t.Helper()
		marker := "relay-test-denied." + id.New()
		if err := delivery.consumers.Publish(testwait.Context(t), &natsgo.Msg{Subject: marker}, nil); err != nil {
			t.Fatalf("publish the denied marker: %v", err)
		}
		logs := testwait.Until(t, "the server to deny the marker on "+marker, func() (string, bool) {
			logs := server.Log()
			return logs, strings.Contains(logs, `Publish Violation - Subject "`+marker+`"`)
		})
		var got int
		for line := range strings.SplitSeq(logs, "\n") {
			if strings.Contains(line, "Publish Violation") && strings.Contains(line, "$JS.API.CONSUMER.") {
				got++
			}
		}
		if got != want {
			t.Fatalf("the server refused %d consumer calls, want %d:\n%s", got, want, logs)
		}
	}

	for i := range 5 {
		register(i)
		fake.Advance(time.Minute)
	}
	requireRefusedCalls(1)

	fake.Advance(6 * time.Minute)
	register(5)
	register(6)
	requireRefusedCalls(2)
	if lines := strings.Count(rig.harness.logs.String(), "every registration is refused until the grant carries them"); lines != 1 {
		t.Fatalf("the missing grant was logged %d times, want once:\n%s", lines, rig.harness.logs.String())
	}
}

// Every session takes its messages from a session consumer this listener manages on a connection
// of its own, so a listener that cannot open that connection waits for it by the start rule
// (openStartConnection) and serves nothing meanwhile. The connection is refused here by the
// account's connection limit, four: the test's two connections and the listener's main client
// and lease connection (openDeliveryLease) take them all, and the session consumers' is the
// fifth. The server refuses each of its dials, a refusal of the server's and not of the
// listener's settings, so the listener stays up and not ready, /livez 204 and /healthz 503
// "starting", and logs the failure at ERROR at each try, after a wait of 1 s and then 2 s
// (refusedBackoff). Once the test closes its two connections, a later try connects, the role
// lane after it, and the listener is ready. It catches a start that exits 1 at the refusal.
func TestAListenerWhoseAccountRefusesItsSessionConsumersConnectionWaitsForASlotThenServes(t *testing.T) {
	t.Parallel()
	serverConfig := `jetstream {}
accounts {
  LISTENER: {
    jetstream: enabled
    users: [ { user: listener, password: listener } ]
    limits: { max_connections: 4 }
  }
}
`
	_, uri := testnats.StartConfig(t, serverConfig, []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	listenertest.Provision(t, uri, nil)
	var held []*natsgo.Conn
	for range 2 {
		conn, err := natsgo.Connect(uri)
		if err != nil {
			t.Fatalf("hold a connection of the account: %v", err)
		}
		t.Cleanup(conn.Close)
		held = append(held, conn)
	}

	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, "session-consumers-refused")
	const (
		while = "its account refused the session consumers' connection"
		line  = "session consumer connection failed; retrying"
	)
	failures := func() []map[string]any {
		return linesIn(listener.Output.String(), line, map[string]any{"level": "ERROR"})
	}
	if !testwait.Holds(60*time.Second, 200*time.Millisecond, func() bool {
		requireLiveAndStarting(t, listener, while)
		return len(failures()) >= 2
	}) {
		t.Fatalf("the listener named the refused connection %d times at ERROR within 60 s, want it named at each try:\n%s",
			len(failures()), listener.Output.String())
	}
	for index, wait := range []string{"1s", "2s"} {
		if record := failures()[index]; record["retry_in"] != wait || !strings.Contains(fmt.Sprint(record["error"]), "maximum account active connections exceeded") {
			t.Fatalf("failure %d = %v, want retry_in %s and the server's refusal", index+1, record, wait)
		}
	}
	requireLiveAndStarting(t, listener, while)
	for _, conn := range held {
		conn.Close()
	}
	listener.waitHealthy(t)
}

type nakLadderAcker struct {
	mu     sync.Mutex
	delays []time.Duration
}

func (a *nakLadderAcker) Ack() error        { return nil }
func (a *nakLadderAcker) InProgress() error { return nil }

func (a *nakLadderAcker) NakWithDelay(delay time.Duration) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.delays = append(a.delays, delay)
	return nil
}

func (a *nakLadderAcker) last() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.delays) == 0 {
		return -1
	}
	return a.delays[len(a.delays)-1]
}

func TestTheNakDelayClimbsWithTheMessagesDeliveryCount(t *testing.T) {
	t.Parallel()
	relays := &sessionRelays{nakDelay: relayNakDelay, replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.New("test"), term: endlessTerm()}
	run := &relayRun{sessionID: "ses_nak_ladder", outstanding: map[string]*relayFrame{}}
	acker := &nakLadderAcker{}
	nakAt := func(delivered uint64) time.Duration {
		t.Helper()
		token := strconv.FormatUint(delivered, 10)
		frame := &relayFrame{run: run, acker: acker, delivered: delivered}
		relays.framesMu.Lock()
		relays.frames[token] = frame
		run.outstanding[token] = frame
		relays.framesMu.Unlock()
		relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + run.sessionID + "." + token, Data: []byte(bus.RelayReplyNak)})
		return acker.last()
	}

	ladder := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	if !slices.ContainsFunc(ladder[1:], func(d time.Duration) bool { return d != relayNakDelay }) {
		t.Fatalf("every rung this row drives is relayNakDelay (%s), so a flat delay would pass it", relayNakDelay)
	}
	for rung, want := range ladder {
		delivered := uint64(rung + 1)
		if got := nakAt(delivered); got != want {
			t.Errorf("the nak of delivery %d asked the server for %s, want %s", delivered, got, want)
		}
	}
	for _, delivered := range []uint64{0, 7, 1000, math.MaxUint64} {
		if got := nakAt(delivered); got != relayNakDelayMax {
			t.Errorf("the nak of delivery %d asked the server for %s, want the ceiling %s", delivered, got, relayNakDelayMax)
		}
	}

	t.Run("short first rung", func(t *testing.T) {
		const ms = time.Millisecond
		short := []time.Duration{50 * ms, 100 * ms, 200 * ms, 400 * ms, 800 * ms,
			1600 * ms, 3200 * ms, 6400 * ms, 12800 * ms, 25600 * ms, 30 * time.Second, 30 * time.Second}
		for i, want := range short {
			delivered := uint64(i + 1)
			if got := relayNakDelayFor(50*ms, delivered); got != want {
				t.Errorf("with a 50 ms first rung, the nak of delivery %d asked for %s, want %s", delivered, got, want)
			}
		}
		for _, delivered := range []uint64{0, 1<<63 - 1, 1 << 63, 1<<63 + 1, math.MaxUint64} {
			if got := relayNakDelayFor(50*ms, delivered); got != relayNakDelayMax {
				t.Errorf("with a 50 ms first rung, the nak of delivery %d asked for %s, want the ceiling %s", delivered, got, relayNakDelayMax)
			}
		}
		if got := relayNakDelayFor(time.Duration(math.MaxInt64), math.MaxUint64); got != relayNakDelayMax {
			t.Errorf("with the largest first rung and delivery count, the nak asked for %s, want the ceiling %s", got, relayNakDelayMax)
		}
	})

}

func TestARefusedFrameIsRelayedAtMost8644TimesOverTheStreamsRetention(t *testing.T) {
	t.Parallel()
	const retention = 72 * time.Hour
	if contracts.DeliveryDuplicateWindow != retention {
		t.Fatalf("the stream's retention is %s, want the %s this row sums the ladder over", contracts.DeliveryDuplicateWindow, retention)
	}
	relays := func(delay func(delivered uint64) time.Duration) uint64 {
		var at time.Duration
		delivered := uint64(1)
		for at+delay(delivered) <= retention {
			at += delay(delivered)
			delivered++
		}
		return delivered
	}
	if flat := relays(func(uint64) time.Duration { return relayNakDelay }); flat != 259_201 {
		t.Fatalf("a flat %s delay counts %d deliveries over %s, want 259,201", relayNakDelay, flat, retention)
	}
	if got := relays(func(delivered uint64) time.Duration { return relayNakDelayFor(relayNakDelay, delivered) }); got != 8_644 {
		t.Errorf("the nak ladder relays a refused frame %d times over the stream's %s retention, want 8,644: 6 deliveries in the first 31 s, then one every %s", got, retention, relayNakDelayMax)
	}
}

func TestEachRelayRunNamesItsFirstUnresolvedCICopyReference(t *testing.T) {
	t.Parallel()
	first := &relayRun{sessionID: "ses_unresolved_copy"}
	if !first.namesUnresolvedCopy(3, false) {
		t.Fatal("the run's first unresolved reference, delivered three times, went unnamed")
	}
	if first.namesUnresolvedCopy(4, false) {
		t.Error("a second unresolved reference of the run, redelivered, was named again")
	}
	if !first.namesUnresolvedCopy(1, false) || !first.namesUnresolvedCopy(5, true) {
		t.Error("a reference first delivered, or one whose give-back failed, went unnamed")
	}
	first.relock(time.Now())
	if !first.namesUnresolvedCopy(6, false) {
		t.Error("the first unresolved reference after the run restarted went unnamed")
	}
	second := &relayRun{sessionID: first.sessionID}
	if !second.namesUnresolvedCopy(7, false) {
		t.Error("a later run of the same session left its first unresolved reference unnamed")
	}
}

func TestTheRelaysNameTheMissingCICopiesOnceAMinuteForEverySession(t *testing.T) {
	t.Parallel()
	const delivered = 10
	missing := func(operatorMade bool) error {
		return bus.MissingStore(cievidence.CopiesStream, operatorMade, false, natsgo.ErrStreamNotFound)
	}
	newRelays := func() (*sessionRelays, *clocktest.Fake) {
		fake := clocktest.New(time.Now())
		return &sessionRelays{nakDelay: relayNakDelay, clock: fake}, fake
	}
	try := func(t *testing.T, relays *sessionRelays, run *relayRun, cause error) (named bool) {
		t.Helper()
		acker := &nakLadderAcker{}
		named, nakErr := relays.giveBackUnresolvedCopy(run, bus.SessionMessage{SessionAcker: acker, Delivered: delivered}, cause)
		if nakErr != nil {
			t.Errorf("give the reference back: %v", nakErr)
		}
		if got := acker.last(); got != relayNakDelayMax {
			t.Errorf("the reference comes back after %s, want %s", got, relayNakDelayMax)
		}
		return named
	}
	for _, row := range []struct {
		name  string
		cause error
		want  []time.Duration
	}{
		{"the stream is missing and an operator step makes it", missing(true), []time.Duration{0, time.Second, 31 * time.Second, 90 * time.Second, 121 * time.Second}},
		{"the stream is missing with the variable unset", missing(false), []time.Duration{0, time.Second, 31 * time.Second, 90 * time.Second, 121 * time.Second}},
		{"the read timed out", context.DeadlineExceeded, []time.Duration{0, time.Second}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relays, fake := newRelays()
			start := fake.Now()
			first, second := &relayRun{sessionID: "ses_waits_first"}, &relayRun{sessionID: "ses_waits_second"}
			var named []time.Duration
			for round := time.Duration(0); round <= 4*relayNakDelayMax; round += relayNakDelayMax {
				for i, run := range []*relayRun{first, second} {
					at := round + time.Duration(i)*time.Second
					fake.Set(start.Add(at))
					if try(t, relays, run, row.cause) {
						named = append(named, at)
					}
				}
			}
			if !slices.Equal(named, row.want) {
				t.Errorf("two sessions that try each %s, a second apart, named the reference at %v, want %v: each run's first, then a line for the process where the run's next try would leave a minute without one", relayNakDelayMax, named, row.want)
			}
		})
	}
	t.Run("a session names the missing stream and leaves", func(t *testing.T) {
		t.Parallel()
		relays, fake := newRelays()
		start := fake.Now()
		stays, leaves := &relayRun{sessionID: "ses_stays"}, &relayRun{sessionID: "ses_leaves"}
		var named []time.Duration
		at := func(after time.Duration, run *relayRun) {
			fake.Set(start.Add(after))
			if try(t, relays, run, missing(true)) {
				named = append(named, after)
			}
		}
		at(0, stays)
		at(30*time.Second, stays)
		at(31*time.Second, leaves)
		at(60*time.Second, stays)
		at(90*time.Second, stays)
		at(120*time.Second, stays)
		if want := []time.Duration{0, 31 * time.Second, 90 * time.Second}; !slices.Equal(named, want) {
			t.Errorf("the missing stream was named at %v, want %v: no two lines further apart than %s once the session that wrote one left", named, want, pace.MissingStoreLine)
		}
	})
}

func withHeldRelayFrame(t *testing.T, rig *relayRig, frame relayedFrame, use func(*relayFrame)) {
	t.Helper()
	rest, _ := strings.CutPrefix(frame.msg.Reply, rig.relays.replyPrefix)
	_, token, _ := strings.Cut(rest, ".")
	rig.relays.framesMu.Lock()
	defer rig.relays.framesMu.Unlock()
	held := rig.relays.frames[token]
	if held == nil {
		t.Fatalf("seq %d is not held by the relay", frame.seq)
	}
	use(held)
}

type recordingNak struct {
	bus.SessionAcker
	delays chan<- time.Duration
}

func (a recordingNak) NakWithDelay(delay time.Duration) error {
	select {
	case a.delays <- delay:
	default:
	}
	return a.SessionAcker.NakWithDelay(delay)
}

func recordRelayNaks(t *testing.T, rig *relayRig, frames []relayedFrame) <-chan time.Duration {
	t.Helper()
	delays := make(chan time.Duration, len(frames))
	for _, frame := range frames {
		withHeldRelayFrame(t, rig, frame, func(held *relayFrame) {
			held.acker = recordingNak{SessionAcker: held.acker, delays: delays}
		})
	}
	return delays
}

func requireImmediateRelayNaks(t *testing.T, delays <-chan time.Duration, count int) {
	t.Helper()
	for i := range count {
		select {
		case got := <-delays:
			if got != 0 {
				t.Fatalf("hand-over nak %d asked for delay %s, want immediate redelivery", i+1, got)
			}
		default:
			t.Fatalf("hand-over sent %d of %d naks, want them all sent before it returned", i, count)
		}
	}
}

func TestARefusedFrameComesBackOnTheLadderRatherThanEverySecond(t *testing.T) {
	t.Parallel()
	const firstDelay = 20 * time.Millisecond
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	if rig.relays.nakDelay != relayNakDelay {
		t.Fatalf("the started relay set must carry production's first rung: nakDelay = %s, want relayNakDelay = %s", rig.relays.nakDelay, relayNakDelay)
	}
	rig.relays.nakDelay = firstDelay
	rig.relays.setOwned(endlessTerm())
	const sessionID = "ses_nak_relay_ladder"
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no consumer name for %s", sessionID)
	}
	conn := rig.harness.client.Conn
	acks := make(chan *natsgo.Msg, 16)
	sub, err := conn.ChanSubscribe("$JS.ACK."+bus.Stream+"."+name+".>", acks)
	if err != nil {
		t.Fatalf("watch %s's consumer acknowledgments: %v", sessionID, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("start watching %s's consumer acknowledgments: %v", sessionID, err)
	}

	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))

	for i := range 3 {
		frames := standIn.receive(t, 1)
		frame := frames[0]
		if frame.item.EventID != stored.EventID || frame.seq != seq {
			t.Fatalf("frame %d carries %d:%s, want the one refused frame %d:%s", i+1, frame.seq, frame.item.EventID, seq, stored.EventID)
		}
		if got := frame.msg.Header.Get(bus.RelayHeaderDelivered); got != strconv.Itoa(i+1) {
			t.Fatalf("frame %d carries %s = %q, want %d", i+1, bus.RelayHeaderDelivered, got, i+1)
		}
		standIn.reply(frame, bus.RelayReplyReceived)
		standIn.reply(frame, bus.RelayReplyNak)
		for {
			msg := testwait.Receive(t, "the NAK sent to NATS", acks)
			kind, body, hasBody := bytes.Cut(msg.Data, []byte(" "))
			if string(kind) != "-NAK" {
				continue
			}
			ack := *msg
			ack.Reply = msg.Subject
			meta, err := ack.Metadata()
			if err != nil {
				t.Fatalf("read the delivery named by NAK %q: %v", msg.Subject, err)
			}
			if meta.NumDelivered != uint64(i+1) || meta.Sequence.Stream != seq {
				t.Fatalf("NAK names delivery %d of stream sequence %d, want delivery %d of %d", meta.NumDelivered, meta.Sequence.Stream, i+1, seq)
			}
			var payload struct {
				Delay time.Duration `json:"delay"`
			}
			if hasBody {
				if err := json.Unmarshal(body, &payload); err != nil {
					t.Fatalf("decode the NAK body for delivery %d: %v", i+1, err)
				}
			}
			if want := firstDelay << i; payload.Delay != want {
				t.Fatalf("the NAK of delivery %d asked the server for %s, want %s", i+1, payload.Delay, want)
			}
			break
		}
	}
	for _, phase := range []string{"probe", "pause", "registration", "role claim refusal", "role copy refusal"} {
		t.Run("paused "+phase, func(t *testing.T) {
			testPausedProbeNakPacing(t, phase)
		})
	}
}

func testPausedProbeNakPacing(t *testing.T, phase string) {
	t.Helper()
	const firstDelay = 20 * time.Millisecond
	const thirdDelay = 80 * time.Millisecond
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock, rig.relays.nakDelay = fake, firstDelay
	rig.relays.setOwned(endlessTerm())
	sessionID := "ses_paused_nak_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	roleRefusal := phase == "role claim refusal" || phase == "role copy refusal"
	const role = "paused-probe-refusal"
	instance := ""
	if phase == "role copy refusal" {
		instance = "paused-probe-refusal-process"
	}
	var first contracts.Envelope
	if roleRefusal {
		grantRoleClaim(t, rig.mux, sessionID, role, instance, false)
		first = listenerTestEnvelope(agent, "probe-role-"+id.New())
		first.Role = role
		if _, err := rig.harness.client.JS().Publish(agent, marshalListenerEnvelope(t, first)); err != nil {
			t.Fatal(err)
		}
	} else {
		first, _ = rig.storeEvent(t, agent)
	}
	var frame relayedFrame
	for delivery := range 3 {
		frame = standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, first)
		if got := frame.msg.Header.Get(bus.RelayHeaderDelivered); got != strconv.Itoa(delivery+1) {
			t.Fatalf("frame has delivery %q, want %d", got, delivery+1)
		}
		if delivery < 2 {
			standIn.reply(frame, bus.RelayReplyNak)
		}
	}
	naks := recordRelayNaks(t, rig, []relayedFrame{frame})
	var run *relayRun
	withHeldRelayFrame(t, rig, frame, func(held *relayFrame) { run = held.run })
	backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	later, _ := rig.storeEvent(t, agent)
	var refuse atomic.Bool
	if roleRefusal {
		refuse.Store(true)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
			relayClaimRead: func(string) error {
				if phase == "role claim refusal" && refuse.Load() {
					return errDelivererRefused
				}
				return nil
			},
			relayCopy: func(string, uint64) error {
				if refuse.Load() {
					return errDelivererRefused
				}
				return nil
			},
		})
		if phase == "role copy refusal" {
			releaseRoleThrough(t, rig.mux, rig.harness.registry, sessionID, role, instance)
		}
	}
	readConsumer := func() *jetstream.ConsumerInfo {
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	before := readConsumer()
	if phase != "pause" {
		fake.Set(backoff)
		if roleRefusal {
			if got := testwait.Receive(t, "the retained role probe's refusal NAK", naks); got != thirdDelay {
				t.Fatalf("role refusal asked for NAK delay %s, want %s", got, thirdDelay)
			}
		} else {
			frame = standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, first)
			fake.AwaitArmedAt(t, "the third delivery probe's receipt wait", fake.Now().Add(relayReceiptWait))
		}
	}
	until := fake.Now().Add(thirdDelay)
	if !roleRefusal {
		standIn.reply(frame, bus.RelayReplyNak)
	}
	rewind := testwait.Context(t)
	testwait.Until(t, "the existing NAK delay to guard the full rewind", func() (string, bool) {
		after, err := rig.consumers.Info(rewind, sessionID)
		if err != nil {
			if testwait.PastGiveUp(rewind) {
				return fmt.Sprintf("armed %v; the next read of the consumer had no answer by the give-up: %v", fake.Armed(), err), false
			}
			t.Fatal(err)
		}
		if after.Name != before.Name || !after.Created.Equal(before.Created) {
			t.Fatalf("%s: a paused probe's NAK recreated the consumer before its %s delay", phase, thirdDelay)
		}
		armed := fake.Armed()
		return fmt.Sprintf("armed %v", armed), slices.ContainsFunc(armed, until.Equal)
	})
	select {
	case got := <-naks:
		t.Fatalf("retained probe NAK invoked the unfenced old acker with %s", got)
	default:
	}
	refuse.Store(false)
	if phase == "role copy refusal" {
		grantRoleClaim(t, rig.mux, sessionID, role, instance, false)
	}
	if phase == "registration" {
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		mark := rig.deps.consumers.mark()
		rig.relays.registered(sessionID, false, mark, relayConsumerFloor{})
		testwait.Until(t, "the relay manager to apply the same-epoch heartbeat", func() (uint64, bool) {
			run.exitMu.Lock()
			defer run.exitMu.Unlock()
			select {
			case got := <-run.resume:
				run.resume <- got
				return got, got == mark
			default:
				return 0, false
			}
		})
		requireRelayStillPaused(t, fake, until, standIn)
		after := readConsumer()
		if after.Name != before.Name || !after.Created.Equal(before.Created) {
			t.Fatal("a same-epoch registration bypassed the retained probe's NAK delay")
		}
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	} else {
		fake.Set(until.Add(-time.Nanosecond))
		requireRelayStillPaused(t, fake, until, standIn)
		after := readConsumer()
		if after.Name != before.Name || !after.Created.Equal(before.Created) {
			t.Fatal("the consumer was recreated before the NAK deadline")
		}
		fake.Set(until)
	}
	frame = standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, first)
	requireSameConsumer(t, "the rewind after the NAK delay", before, readConsumer())
	standIn.reply(frame, bus.RelayReplyDone)
	frame = standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, later)
	standIn.reply(frame, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, frame.seq)
}

func TestDecodeStoredEnvelopeTakesWhatASendNowRefuses(t *testing.T) {
	t.Parallel()
	const past = 1 << 53
	for _, row := range []struct {
		name, members string
		read          func(contracts.Envelope) bool
	}{
		{"a time past every whole double and a body of one character", `"expires_at":9007199254740992,"github_body":"x"`, func(item contracts.Envelope) bool {
			return item.ExpiresAt != nil && *item.ExpiresAt == past && item.GithubBody == "x"
		}},
		{"a holder epoch below 1", `"holder_epoch":0`, func(item contracts.Envelope) bool {
			return item.HolderEpoch != nil && *item.HolderEpoch == 0
		}},
	} {
		body := []byte(`{"event_id":"e1","source":"agent","source_event_id":"s1","topic":"notifications.agent.INFRA.x","dedupe_key":"d1","issued_at":1700000000,"payload_summary":"p","trace_id":"t1",` + row.members + `}`)
		var item contracts.Envelope
		if err := decodeStoredEnvelope(body, &item); err != nil {
			t.Errorf("%s: decodeStoredEnvelope = %v; want the stored message, since a refusal hands it to nobody", row.name, err)
			continue
		}
		if !row.read(item) {
			t.Errorf("%s: the stored message reads as %+v, want the values it holds", row.name, item)
		}
		if err := item.ValidateSend(); err == nil {
			t.Errorf("%s: a send takes the message, so it is no message that a send refuses", row.name)
		}
	}
}

func TestDecodeStoredEnvelopeTakesNoCaseFoldedFormatMember(t *testing.T) {
	t.Parallel()
	for _, member := range []string{`"Format":"x"`, `"FORMAT":0`, `"fOrMaT":null`} {
		body := []byte(`{"event_id":"e1","source":"agent","source_event_id":"s1","topic":"notifications.agent.INFRA.x","dedupe_key":"d1","issued_at":1700000000,"payload_summary":"p","trace_id":"t1",` + member + `}`)
		var item contracts.Envelope
		if err := decodeStoredEnvelope(body, &item); err != nil {
			t.Errorf("%s: decodeStoredEnvelope = %v; want the envelope decoded with no format", member, err)
		}
	}
}

func TestDecodeStoredEnvelopeTakesAndRefusesEachFieldsForms(t *testing.T) {
	t.Parallel()
	const fields = `"event_id":"e1","source":"agent","source_event_id":"s1","topic":"notifications.agent.INFRA.x","dedupe_key":"d1","payload_summary":"p","trace_id":"t1"`
	for _, row := range []struct {
		name, body string
		taken      bool
		format     contracts.EnvelopeFormat
	}{
		{"a payload that is an object", `{` + fields + `,"issued_at":1700000000,"payload":{}}`, false, 0},
		{"an issued_at that is text", `{` + fields + `,"issued_at":"1700000000"}`, false, 0},
		{"an expects_reply that is true", `{` + fields + `,"issued_at":1700000000,"expects_reply":true}`, false, 0},
		{"a sender that is text", `{` + fields + `,"issued_at":1700000000,"sender":"ses_sender"}`, false, 0},
		{"a byte order mark", "\xef\xbb\xbf" + `{` + fields + `,"issued_at":1700000000}`, false, 0},
		{"a role that is null", `{` + fields + `,"issued_at":1700000000,"role":null}`, true, 0},
		{"a later format", `{` + fields + `,"issued_at":1700000000,"format":2}`, true, 2},
		{"no format", `{` + fields + `,"issued_at":1700000000}`, true, 0},
	} {
		var item contracts.Envelope
		if err := decodeStoredEnvelope([]byte(row.body), &item); (err == nil) != row.taken || item.Format != row.format {
			t.Errorf("%s: decodeStoredEnvelope = format %v, %v; want it taken %t with format %v", row.name, item.Format, err, row.taken, row.format)
		}
	}
}

func TestDecodeStoredEnvelopeTakesExactKeysAlone(t *testing.T) {
	t.Parallel()
	plain := listenerTestEnvelope("notifications.github.acme.private.push", "exact-keys")
	for _, member := range []string{
		`"Topic":"notifications.team.a"`, `"TOPIC":"notifications.team.a"`, `"Role":"INFRA.reviewer"`, `"Dedupe_Key":"another"`, `"Issued_At":"text"`, `"PAYLOAD":{}`,
		`"role":"INFRA.reviewer","role":null`, `"topic":"notifications.team.a","topic":"` + plain.Topic + `"`,
	} {
		var item contracts.Envelope
		body := fmt.Appendf(bytes.TrimSuffix(marshalListenerEnvelope(t, plain), []byte("}")), ",%s}", member)
		if err := decodeStoredEnvelope(body, &item); err != nil || !reflect.DeepEqual(item, plain) {
			t.Errorf("a message with %s after its fields reads as %+v, %v; want %+v", member, item, err, plain)
		}
	}
}

func TestTheRelayWithholdsAnotherSessionsFormAndShowsItsOwnUnderItsAgentSubject(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	rig := newRelayRigPatient(t, func(relays *sessionRelays) { relays.privateWithheld = newPrivateWithheldCounter(met) })
	js := rig.harness.client.JS()
	addStreamSubject(t, js, native.BrokerWakePrefix+">")
	addStreamSubject(t, js, native.NoticePrefix+">")
	const a, b = "ses_relay_forms_a", "ses_relay_forms_b"
	ownA, ownB := contracts.LegacyAgentSubject(a), contracts.LegacyAgentSubject(b)
	wake, notice := "notifications.envoy.brokerwake."+a, "notifications.envoy.notice.PRIV."+a
	mergeState := "notifications.github._._.merge_state." + a + ".acme.widgets.7"
	standInA := startSessionStandIn(t, rig.url, a, answerDone)
	standInB := startSessionStandIn(t, rig.url, b, answerDone)
	rig.subscribe(t, consumerRegistration(a, "epoch-1", "notifications.dispatch.>"))
	rig.subscribe(t, consumerRegistration(b, "epoch-1", "notifications.dispatch.>", "notifications.github.>", mergeState, wake, notice))

	type stored struct {
		eventID string
		data    []byte
		seq     uint64
	}
	store := func(subject, topic string, lane func(nonce string) (string, error)) stored {
		t.Helper()
		item := listenerTestEnvelope(topic, "relay-form-"+id.New())
		msg := &natsgo.Msg{Subject: subject, Header: natsgo.Header{}, Data: marshalListenerEnvelope(t, item)}
		if lane != nil {
			msgID, err := lane(id.New())
			if err != nil {
				t.Fatalf("build the lane's message id: %v", err)
			}
			msg.Header.Set(natsgo.MsgIdHdr, msgID)
		}
		ack, err := js.PublishMsg(msg)
		if err != nil {
			t.Fatalf("store a copy on %s: %v", subject, err)
		}
		return stored{eventID: item.EventID, data: msg.Data, seq: ack.Sequence}
	}
	copies := []stored{
		store("notifications.dispatch.agent.PRIV."+a, contracts.AgentSubject("PRIV", a), nil),
		store(mergeState, ownA, nil),
		store(wake, ownA, native.BrokerWakeMessageID),
		store(notice, ownA, native.NoticeKeptMessageID),
	}
	store("notifications.dispatch.agent."+a, ownA, nil)
	markerA, _ := rig.storeEvent(t, ownA)
	markerB, _ := rig.storeEvent(t, ownB)

	for i, frame := range standInA.receive(t, len(copies)) {
		want := copies[i]
		if frame.item.EventID != want.eventID || frame.seq != want.seq {
			t.Fatalf("A's frame %d is event %s at %d, want %s at %d", i, frame.item.EventID, frame.seq, want.eventID, want.seq)
		}
		if shown := frame.msg.Header.Values(bus.RelayHeaderSubject); !slices.Equal(shown, []string{ownA}) {
			t.Errorf("A's frame of the copy at %d names %s %v, want %s alone", want.seq, bus.RelayHeaderSubject, shown, ownA)
		}
		if !bytes.Equal(frame.msg.Data, want.data) {
			t.Errorf("A's frame of the copy at %d carries %s, want the stored bytes %s", want.seq, frame.msg.Data, want.data)
		}
	}
	standInA.noneBefore(t, markerA)
	standInB.noneBefore(t, markerB)
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if got, want := counterValue(t, recorder.Body.String(), `envoy_private_frames_withheld_total{reason="`+withheldAnotherSessionForm+`"}`), int64(len(copies)+2); got != want {
		t.Errorf("the relay counted %d frames withheld under %s, want %d: B's copy of each of A's forms and each session's copy that names no session", got, withheldAnotherSessionForm, want)
	} else if lines := linesIn(rig.harness.logs.String(), "listener withheld a frame from a session", map[string]any{"level": "INFO", "reason": withheldAnotherSessionForm}); int64(len(lines)) != want {
		t.Errorf("the relay logged %d of the %d withheld copies at INFO:\n%s", len(lines), want, rig.harness.logs.String())
	}
}

// A relay run gives back what it holds only until another pod may act on the session's consumer
// (sessionRelays.handOverLeft, lease.UntilHandedOver). A run whose term's lease passed its loss
// deadline before the term's end reached it gives back nothing, neither the frame it published nor
// the message its pull still holds: the pod that holds the lease next may already have created the
// consumer again under the same name, and a nak of the deleted consumer's delivery names that
// pod's own delivery of the message (nats-server v2.15.1 server/consumer.go:3254-3261, processNak),
// which then reaches the session again, behind later messages. Its hand-over line says the pod
// that relays the session next sends them once more. A run stopped inside its lease, as a graceful
// stop stops it before it releases the lease, gives both back and says so.
//
// The relay runs on a fake clock, and the lease on a fake clock of its own, which only the row
// moves. The run's first frame is held at its publish, so the frame awaits an answer and the
// second message waits in the pull. The row reads every acknowledgement of the session's consumer
// on the wire, through a subscription of its own, and reads it once both the relay's
// session-consumer connection and its own have been flushed after the hand-over line, so a nak the
// run sent before its line is in hand by then.
func TestARelayStoppedPastItsLeaseGivesBackNothingAndOneStoppedInsideItGivesBackItsFrameAndItsPull(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		past bool
	}{
		{name: "inside its lease"},
		{name: "past its loss deadline", past: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			rig.relays.clock = clocktest.New(time.Unix(0, 0))
			holdRouteBounds(rig.deps)
			leaseClock := newFakeLeaseClock()
			held, _, term := heldLongLease(t, leaseClock)
			sessionID := "ses_hand_back_bound_" + id.New()

			standIn := startSessionStandIn(t, rig.url, sessionID, nil)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			warm, warmSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			reached := make(chan struct{}, 1)
			var armed atomic.Bool
			realPublish := rig.relays.delivery.consumers.Publish
			rig.relays.publish = func(ctx context.Context, msg *natsgo.Msg, bound bus.ConsumerBound) error {
				if !armed.Load() {
					return realPublish(ctx, msg, bound)
				}
				select {
				case reached <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return ctx.Err()
			}
			rig.relays.setOwned(&relayTerm{
				ctx:        context.Background(),
				untilLoss:  func() time.Duration { return held.UntilLoss(term) },
				handedOver: func() time.Duration { return held.UntilHandedOver(term) },
			})
			warmed := standIn.receive(t, 1)
			requireFrames(t, warmed, warm)
			standIn.reply(warmed[0], bus.RelayReplyDone)
			awaitAckState(t, rig.consumers, sessionID, 0, warmSeq)
			naked := watchConsumerNaks(t, rig, sessionID)
			armed.Store(true)
			_, firstSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			_, secondSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			testwait.Receive(t, "the relay of session "+sessionID+" to reach its first frame's publish", reached)
			awaitAckState(t, rig.consumers, sessionID, 2, warmSeq)
			if err := rig.relays.delivery.consumers.ReadDelivered(testwait.Context(t)); err != nil {
				t.Fatalf("read what the server delivered to the session-consumer connection: %v", err)
			}
			if row.past {
				leaseClock.advance(30 * time.Second)
				if loss, handOver := held.UntilLoss(term), held.UntilHandedOver(term); loss != 0 || handOver != 0 {
					t.Fatalf("pod-a's lease has %s left before its loss deadline and %s before its hand-over bound, want neither", loss, handOver)
				}
			}
			rig.relays.clearOwned(nil)
			awaitLogLine(t, rig, "session relay stopped;")
			record := handOverLineNaming(t, rig.harness.logs.String(), sessionID)
			naks := naked()

			if row.past {
				if len(naks) != 0 {
					t.Fatalf("the run stopped past its lease's loss deadline naked seq %v, want nothing: another pod may hold the lease and have created the consumer again", naks)
				}
				if record["msg"] != relayHandOverPastBoundLine || record["returned"] != float64(0) || record["reason"] != relayCancelTermEnded.String() {
					t.Fatalf("the hand-over line of session %s is %v; want the line of a hand-over whose bound ran out, for term_ended, with nothing returned", sessionID, record)
				}
				return
			}
			if want := []uint64{firstSeq, secondSeq}; !slices.Equal(naks, want) {
				t.Fatalf("the run stopped inside its lease naked seq %v, want %v: the frame it published and the message its pull held", naks, want)
			}
			whole, _ := relayHandOverLines(relayCancelTermEnded)
			if record["msg"] != whole || record["returned"] != float64(2) {
				t.Fatalf("the hand-over line of session %s is %v; want the whole one with both messages returned", sessionID, record)
			}
		})
	}
}

type consumerAnswer struct {
	kind string
	seq  uint64
}

func watchConsumerAnswers(t *testing.T, rig *relayRig, sessionID string) func() []consumerAnswer {
	t.Helper()
	acks := make(chan *natsgo.Msg, 64)
	observer := rig.harness.client.Conn
	sub, err := observer.ChanSubscribe("$JS.ACK."+bus.Stream+"."+fixedConsumerName(t, sessionID)+".>", acks)
	if err != nil {
		t.Fatalf("watch %s's consumer acknowledgements: %v", sessionID, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("start watching %s's consumer acknowledgements: %v", sessionID, err)
	}
	return func() []consumerAnswer {
		t.Helper()
		if err := rig.relays.delivery.consumers.ReadDelivered(testwait.Context(t)); err != nil {
			t.Fatalf("flush the relay's session-consumer connection: %v", err)
		}
		if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the row's own connection: %v", err)
		}
		var answers []consumerAnswer
		for len(acks) > 0 {
			msg := <-acks
			kind, _, _ := bytes.Cut(msg.Data, []byte(" "))
			ack := *msg
			ack.Reply = msg.Subject
			meta, err := ack.Metadata()
			if err != nil {
				t.Fatalf("read the delivery named by the answer %q to %q: %v", msg.Data, msg.Subject, err)
			}
			answers = append(answers, consumerAnswer{kind: string(kind), seq: meta.Sequence.Stream})
		}
		return answers
	}
}

func watchConsumerNaks(t *testing.T, rig *relayRig, sessionID string) func() []uint64 {
	t.Helper()
	answers := watchConsumerAnswers(t, rig, sessionID)
	return func() []uint64 {
		t.Helper()
		var naked []uint64
		for _, answer := range answers() {
			if answer.kind != "-NAK" {
				t.Fatalf("the relay answered the consumer %s for seq %d, want only naks or nothing", answer.kind, answer.seq)
			}
			naked = append(naked, answer.seq)
		}
		slices.Sort(naked)
		return naked
	}
}

// A relay whose session moved to another machine gives back nothing it held: the session is no
// longer this listener's to relay (relayCancelNotOurs), so its consumer is no longer this pod's to
// act on. The relay that takes the session over restarts the consumer at its ack floor, which
// sends each message once more; where that restart has created the consumer again under the same
// name, a nak of this relay's would name that relay's own delivery of the message (nats-server
// v2.15.1 server/consumer.go:3254-3261, processNak) and send it to the session again, behind later
// messages. The row moves the session by writing its entry for another machine, as that machine's
// listener writes it at the session's registration there, and reads the naks on the wire.
func TestARelayWhoseSessionMovedToAnotherMachineGivesBackNothing(t *testing.T) {
	t.Parallel()
	rig, sessionID, _, _ := relayHoldingOneMessage(t, "ses_moved_away_")
	naked := watchConsumerNaks(t, rig, sessionID)
	entry, err := rig.harness.sessions.Get(sessionID)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", sessionID, err)
	}
	entry.MachineID = "another-machine"
	if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
		t.Fatalf("move %s to another machine: %v", sessionID, err)
	}
	awaitLogLine(t, rig, "session relay stopped;")
	record := handOverLineNaming(t, rig.harness.logs.String(), sessionID)
	if naks := naked(); len(naks) != 0 {
		t.Fatalf("the relay of the session that moved to another machine naked seq %v, want nothing", naks)
	}
	whole, _ := relayHandOverLines(relayCancelNotOurs)
	if record["msg"] != whole || record["reason"] != relayCancelNotOurs.String() || record["returned"] != float64(0) {
		t.Fatalf("the hand-over line of session %s is %v; want the line of a session no longer this listener's, for %s, with nothing returned", sessionID, record, relayCancelNotOurs)
	}
}

// A relay whose session moved to another machine passes on none of the session's naks or progress,
// only its done: from the move the session's consumer is the other machine's relay's to act on
// (relayCancelNotOurs), and that relay's restart at the ack floor can have created the consumer
// again under the same name, where a nak of the deleted consumer's delivery names that relay's own
// delivery of the message (nats-server v2.15.1 server/consumer.go:3254-3261, processNak) and has it
// sent to the session again, behind later messages; a progress would hold back that relay's
// redelivery. A done is acked as it is past any bound (onReply). The row moves the session by
// writing its entry for another machine, in each of the two cases relayAnswersOnceTheSessionLeft
// runs: the session answers once the relay loop has stopped the run for the move ("stopped"), or
// its answers are held unread until the run's hand-over reads them ("handing over"). A relay that
// judged the session's nak and progress by its machine's receive term alone (handOverLeft) passed
// both on in either case.
func TestARelayWhoseSessionMovedToAnotherMachinePassesOnOnlyTheSessionsDone(t *testing.T) {
	t.Parallel()
	moveAway := func(t *testing.T, rig *relayRig, sessionID string) {
		t.Helper()
		entry, err := rig.harness.sessions.Get(sessionID)
		if err != nil {
			t.Fatalf("read the entry of %s: %v", sessionID, err)
		}
		entry.MachineID = "another-machine"
		if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
			t.Fatalf("move %s to another machine: %v", sessionID, err)
		}
	}
	for _, answered := range []string{"stopped", "handing over"} {
		t.Run(answered, func(t *testing.T) {
			t.Parallel()
			got, seqs, record := relayAnswersOnceTheSessionLeft(t, answered, "ses_moved_answers_", "the move", moveAway, nil)
			want := []consumerAnswer{{kind: "+ACK", seq: seqs[2]}}
			if !slices.Equal(got, want) {
				t.Fatalf("the relay of the session that moved to another machine answered the consumer %v, want %v: the session's done for seq %d acked, and neither its nak for seq %d nor its progress for seq %d passed on", got, want, seqs[2], seqs[0], seqs[1])
			}
			whole, _ := relayHandOverLines(relayCancelNotOurs)
			if record["msg"] != whole || record["reason"] != relayCancelNotOurs.String() || record["returned"] != float64(0) {
				t.Fatalf("the hand-over line of the session is %v; want the line of a session no longer this listener's, for %s, with nothing returned", record, relayCancelNotOurs)
			}
		})
	}
}

// A relay whose session's record went gives back nothing it held and passes on none of the
// session's naks or progress, only its done, as a relay whose session moved does: no listener
// relays a session with no record (relayCancelSessionGone), so the relay that takes the session
// next is that of the listener it registers through again, which can be another machine's, whose
// restart at the ack floor can have created the consumer again under the same name before a nak of
// this relay's lands there (processNak, as above). The row deletes the session's record, as a lapse
// or a clean stop takes it, and once the relay loop has stopped the run for that ("stopped"), or
// once the run's hand-over reads the answers its connection holds ("handing over"), writes the
// session's entry again for another machine, as that machine's listener writes it at the session's
// registration there, and waits until this listener's cache holds it. The session's answers and
// the run's hand-over then reach this relay after the session registered on that machine. A relay
// that judged them by its machine's receive term alone passed the nak and the progress on and gave
// the frames still unanswered back with naks.
func TestARelayWhoseSessionLostItsRecordPassesOnOnlyTheSessionsDone(t *testing.T) {
	t.Parallel()
	for _, answered := range []string{"stopped", "handing over"} {
		t.Run(answered, func(t *testing.T) {
			t.Parallel()
			var entry session.SessionEntry
			dropRecord := func(t *testing.T, rig *relayRig, sessionID string) {
				t.Helper()
				var err error
				if entry, err = rig.harness.sessions.Get(sessionID); err != nil {
					t.Fatalf("read the entry of %s: %v", sessionID, err)
				}
				if err := rig.harness.sessions.Delete(context.Background(), sessionID); err != nil {
					t.Fatalf("delete the record of %s, as its lapse or a clean stop takes it: %v", sessionID, err)
				}
			}
			registerElsewhere := func(t *testing.T, rig *relayRig, sessionID string) {
				t.Helper()
				entry.MachineID = "another-machine"
				if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
					t.Fatalf("register %s again on another machine: %v", sessionID, err)
				}
				testwait.Until(t, "this listener's session cache to hold "+sessionID+" on another machine", func() (string, bool) {
					held, err := rig.harness.sessions.Get(sessionID)
					if err != nil {
						return err.Error(), false
					}
					return "machine " + held.MachineID, held.MachineID == "another-machine"
				})
			}
			got, seqs, record := relayAnswersOnceTheSessionLeft(t, answered, "ses_gone_answers_", "the record's delete", dropRecord, registerElsewhere)
			want := []consumerAnswer{{kind: "+ACK", seq: seqs[2]}}
			if !slices.Equal(got, want) {
				t.Fatalf("the relay of the session whose record went answered the consumer %v once the session registered on another machine, want %v: the session's done for seq %d acked, neither its nak for seq %d nor its progress for seq %d passed on, and nothing given back", got, want, seqs[2], seqs[0], seqs[1])
			}
			whole, _ := relayHandOverLines(relayCancelSessionGone)
			if record["msg"] != whole || record["reason"] != relayCancelSessionGone.String() || record["returned"] != float64(0) {
				t.Fatalf("the hand-over line of the session is %v; want the line of a session with no record, for %s, with nothing returned", record, relayCancelSessionGone)
			}
		})
	}
}

func relayAnswersOnceTheSessionLeft(t *testing.T, answered, prefix, why string, leave, left func(t *testing.T, rig *relayRig, sessionID string)) (got []consumerAnswer, seqs []uint64, record map[string]any) {
	t.Helper()
	rig, _ := newRelayRigOnFakeClock(t)
	sessionID := prefix + id.New()
	var arrived, reading <-chan struct{}
	letReplies := func() {}
	if answered == "handing over" {
		arrived, reading, letReplies = holdReplies(t, rig, 1)
	}
	var armed atomic.Bool
	reached, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	realPublish := rig.relays.delivery.consumers.Publish
	rig.relays.publish = func(ctx context.Context, msg *natsgo.Msg, bound bus.ConsumerBound) error {
		if msg.Subject == bus.DeliverSubject(sessionID) && armed.CompareAndSwap(true, false) {
			close(reached)
			<-ctx.Done()
			close(cancelled)
			<-release
			return ctx.Err()
		}
		return realPublish(ctx, msg, bound)
	}
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	answers := watchConsumerAnswers(t, rig, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	agent := contracts.LegacyAgentSubject(sessionID)
	items := make([]contracts.Envelope, 0, 3)
	seqs = make([]uint64, 0, 3)
	for range 3 {
		item, seq := rig.storeEvent(t, agent)
		items, seqs = append(items, item), append(seqs, seq)
	}
	frames := standIn.receive(t, 1)
	standIn.reply(frames[0], bus.RelayReplyReceived)
	frames = append(frames, standIn.receive(t, 2)...)
	requireFrames(t, frames, items...)
	awaitAckState(t, rig.consumers, sessionID, 3, 0)
	answer := func() {
		standIn.reply(frames[0], bus.RelayReplyNak)
		standIn.reply(frames[1], bus.RelayReplyProgress)
		standIn.reply(frames[2], bus.RelayReplyDone)
	}
	afterLeaving := func() {
		if left != nil {
			left(t, rig, sessionID)
		}
	}

	switch answered {
	case "stopped":
		armed.Store(true)
		rig.storeEvent(t, agent)
		testwait.Receive(t, "the relay of "+sessionID+" to reach its fourth frame's publish", reached)
		leave(t, rig, sessionID)
		testwait.Receive(t, "the relay loop to stop the run of "+sessionID+" for "+why, cancelled)
		afterLeaving()
		answer()
		if err := rig.relays.delivery.consumers.ReadDelivered(testwait.Context(t)); err != nil {
			t.Fatalf("read the session's answers on the relay's session-consumer connection: %v", err)
		}
		letGo()
	case "handing over":
		answer()
		testwait.Receive(t, "the session's first answer to reach the relay's reply handler", arrived)
		leave(t, rig, sessionID)
		testwait.Receive(t, "the run's hand-over to read the answers its connection holds", reading)
		afterLeaving()
		letReplies()
	}

	awaitLogLine(t, rig, "session relay stopped;")
	record = handOverLineNaming(t, rig.harness.logs.String(), sessionID)
	got = answers()
	t.Logf("the relay answered the consumer %v after %s", got, why)
	return got, seqs, record
}
