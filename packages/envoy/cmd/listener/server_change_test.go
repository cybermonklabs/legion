//go:build serverchange

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	serverChangeSession  = "ses_server_change_standin"
	serverChangeRole     = "server-change-holder"
	serverChangeTeam     = "notifications.team.server-change"
	serverChangeCaptured = "notifications.whatsapp.legion-test.server_change"
	serverChangeReplicas = 3

	serverChangeSendInterval          = 250 * time.Millisecond
	serverChangeDisruptionsOfEachKind = 2
	serverChangeGateWindow            = 1500 * time.Millisecond
	serverChangeReconnectWait         = 2 * time.Second
	serverChangeQuiet                 = 3 * time.Second
	serverChangeConsumerRead          = time.Second
	serverChangeSettle                = 8 * time.Second
	serverChangeUnconfirmedTail       = 5 * time.Second
	serverChangeReapInterval          = 10 * time.Second

	serverChangeAttemptTimeout = contracts.ListenerCallTimeout
	serverChangeRetryDelay     = contracts.ListenerCallRetryDelay

	serverChangeRecovery = time.Minute
)

const (
	kindRole = iota
	kindTeam
	kindCaptured
	kindCount
)

var serverChangeKinds = [kindCount]struct{ name, topic string }{
	{"role", contracts.RoleTopicPrefix + serverChangeRole},
	{"team", serverChangeTeam},
	{"captured", serverChangeCaptured},
}

type soakMessage struct {
	kind, number int
	queuedAt     time.Time
	writtenAt    []time.Time
	done         chan struct{}
	failure      string
	unconfirmed  bool
}

func (m *soakMessage) writtenBetween(from, to time.Time) bool {
	return slices.ContainsFunc(m.writtenAt, func(at time.Time) bool {
		return !at.Before(from) && at.Before(to)
	})
}

type soakFrame struct {
	kind, number  int
	envelope      contracts.Envelope
	subject       string
	sequence      uint64
	at            time.Time
	donePublished bool
}

func (frame soakFrame) completedReplayOf(held *soakFrame, reconnected time.Time) bool {
	return frame.donePublished && frame.kind == held.kind && frame.number == held.number &&
		frame.sequence == held.sequence && frame.at.After(reconnected)
}

type soakOutage struct {
	dropped, reconnected time.Time
	server               string
}

type soakDisruption struct {
	kind           string
	target         string
	outage         soakOutage
	registersAgain bool
	heldFrame      *soakFrame
}

type serverChangeSoak struct {
	cluster *testnats.Cluster
	holder  *listenerProcess
	sender  *listenerProcess
	via     *listenerProcess
	gates   []*testnats.Gate
	standIn *natsgo.Conn
	js      natsgo.JetStreamContext
	streams natsgo.JetStreamContext
	copied  []string
	client  *http.Client
	stopped chan struct{}

	dropped       chan time.Time
	reconnected   chan string
	calls         sync.WaitGroup
	marker        contracts.Envelope
	markerDone    chan uint64
	plantFrame    chan *natsgo.Msg
	plantReleased bool

	registration []byte

	consumerMissingBeforeRegistration bool

	mu               sync.Mutex
	reconnectWait    *soakReconnectWait
	messages         []*soakMessage
	frames           []soakFrame
	holdNext         chan soakFrame
	heldFrame        *soakFrame
	strays           []string
	outages          []soakOutage
	disruptions      []soakDisruption
	quiet            [][2]time.Time
	registerFailures []string
	replyFailures    []string
	registeredAgain  struct {
		at        time.Time
		connected bool
	}
}

type soakReconnectWait struct {
	waiting chan struct{}
	resume  chan struct{}
}

type serverChangeRun struct {
	name              string
	sendThroughHolder bool
}

// If this test fails because it is brittle, delete it.
func TestServerChange(t *testing.T) {
	t.Parallel()
	runs := []serverChangeRun{
		{name: "senders through S"},
		{name: "senders through H", sendThroughHolder: true},
	}
	for _, run := range runs {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			runServerChange(t, run)
		})
	}
}

func runServerChange(t *testing.T, run serverChangeRun) {
	cluster := testnats.StartCluster(t, 3)
	binary := cmdtest.Build(t, "envoy-listener")
	urls := cluster.URLs()
	env := []string{"ENVOY_NATS_REPLICAS=" + strconv.Itoa(serverChangeReplicas), "ENVOY_SESSION_REAP_INTERVAL=" + serverChangeReapInterval.String()}
	holderURLs := strings.Join(urls, ",")
	listenertest.Provision(t, holderURLs, env)
	holder := startListenerProcessAsIs(t, binary, holderURLs, "holder-host", env...)
	sender := startListenerProcessAsIs(t, binary, strings.Join([]string{urls[2], urls[0], urls[1]}, ","), "sender-host", env...)
	holder.waitHealthy(t)
	sender.waitHealthy(t)
	via := sender
	if run.sendThroughHolder {
		via = holder
	}

	checks, err := natsgo.Connect(cluster.URL(), natsgo.Timeout(time.Second), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond))
	if err != nil {
		t.Fatalf("connect the test's own client to the cluster: %v", err)
	}
	t.Cleanup(checks.Close)
	js, err := checks.JetStream(natsgo.MaxWait(2 * time.Second))
	if err != nil {
		t.Fatalf("open JetStream on the test's own client: %v", err)
	}
	streams, err := checks.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for the streams on the test's own client: %v", err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 64
	s := &serverChangeSoak{
		cluster:     cluster,
		holder:      holder,
		sender:      sender,
		via:         via,
		js:          js,
		streams:     streams,
		client:      &http.Client{Transport: transport},
		stopped:     make(chan struct{}),
		dropped:     make(chan time.Time, 1),
		reconnected: make(chan string, 1),
		marker:      newEnvelope("agent", contracts.LegacyAgentSubject(serverChangeSession), "server-change final relay marker"),
		markerDone:  make(chan uint64, 1),
	}
	s.plantFrame = make(chan *natsgo.Msg, 1)
	stop := sync.OnceFunc(func() { close(s.stopped) })
	t.Cleanup(stop)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("holder listener H, last lines:\n%s", lastLines(holder.Output.String(), 300))
			t.Logf("sender listener S, last lines:\n%s", lastLines(sender.Output.String(), 300))
		}
	})
	s.awaitReplicated(t)
	if (&bus.Client{}).UsesCoreTransport(serverChangeCaptured) || (&bus.Client{}).UsesCoreTransport(serverChangeTeam) {
		t.Fatalf("the stream must store the team topic %s and the captured topic %s: a session reads only what its own consumer holds",
			serverChangeTeam, serverChangeCaptured)
	}
	if !(&bus.Client{}).UsesCoreTransport(serverChangeKinds[kindRole].topic) {
		t.Fatalf("the role lane %s must take core NATS, so its sender's message reaches the stand-in only as the listener's stored forward",
			serverChangeKinds[kindRole].topic)
	}

	s.startStandIn(t)
	s.awaitStandInSeenBySenders(t)

	stopSending := make(chan struct{})
	var senders sync.WaitGroup
	sendStart := time.Now()
	for kind := range kindCount {
		senders.Go(func() { s.sendEvery(kind, stopSending) })
	}
	settledThrough := s.quietSending(t, 0, false)
	moves := 2 * serverChangeDisruptionsOfEachKind
	for move := range moves {
		s.disrupt(t, move%2 == 0, move == moves/2)
		settledThrough = s.quietSending(t, settledThrough, true)
	}
	close(stopSending)
	senders.Wait()
	sending := time.Since(sendStart)
	finished := make(chan struct{})
	go func() {
		s.calls.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(2*serverChangeAttemptTimeout + serverChangeRetryDelay + 5*time.Second):
		t.Fatalf("publish calls were still running past envoy-client's two attempts after the last send")
	}
	s.awaitFinalRelay(t)
	stop()

	t.Logf("sent for %s with %d disruptions", sending.Round(time.Millisecond), len(s.disruptions))
	s.assert(t)
}

func (s *serverChangeSoak) startStandIn(t *testing.T) {
	t.Helper()
	gateURLs := make([]string, len(s.cluster.Servers))
	for i, server := range s.cluster.Servers {
		gate := testnats.StartGate(t, server)
		s.gates = append(s.gates, gate)
		gateURLs[i] = gate.URL()
	}
	conn, err := natsgo.Connect(strings.Join(gateURLs, ","),
		natsgo.Name("server-change stand-in"),
		natsgo.Timeout(time.Second),
		natsgo.MaxReconnects(-1),
		natsgo.ReconnectWait(serverChangeReconnectWait),
		natsgo.CustomReconnectDelay(s.waitBeforeReconnect),
		natsgo.DisconnectErrHandler(func(*natsgo.Conn, error) { s.onDrop(time.Now()) }),
		natsgo.ReconnectHandler(func(c *natsgo.Conn) { s.onReconnect(time.Now(), c.ConnectedServerName()) }),
	)
	if err != nil {
		t.Fatalf("connect the stand-in through its gates: %v", err)
	}
	t.Cleanup(conn.Close)
	s.standIn = conn
	agentSubject := contracts.LegacyAgentSubject(serverChangeSession)
	if _, err := conn.Subscribe(bus.DeliverSubject(serverChangeSession), s.receive); err != nil {
		t.Fatalf("the stand-in subscribe its relay subject: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the stand-in's subscription: %v", err)
	}

	registration, err := json.Marshal(listenerwire.SubscribeRequest{
		SessionID:      serverChangeSession,
		Dir:            "/server-change",
		Topics:         []string{agentSubject, serverChangeTeam, serverChangeCaptured},
		Title:          "server-change stand-in",
		SelfSubscribed: true,
		Delivery:       &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
	})
	if err != nil {
		t.Fatalf("marshal the stand-in's registration: %v", err)
	}
	s.postListenerUntilAccepted(t, "the stand-in's registration", "/v1/interests/subscribe", registration)
	postListener(t, s.holder.port, "/v1/roles/set", `{"session_id":"`+serverChangeSession+`","role":"`+serverChangeRole+`"}`)
	s.registration = registration
}

func (s *serverChangeSoak) postListenerUntilAccepted(t *testing.T, what, path string, body []byte) {
	t.Helper()
	bound := listenerWaitBound(t)
	deadline := time.Now().Add(bound)
	for {
		status, answer, err := s.call(s.holder.port, http.MethodPost, path, json.RawMessage(body), listenerWaitBound(t), nil)
		if err == nil && status == http.StatusOK {
			return
		}
		if !(err == nil && status == http.StatusServiceUnavailable && strings.Contains(string(answer), `"reason":"`+string(refusedConsumerError)+`"`)) {
			t.Fatalf("%s: status %d: %s %v", path, status, answer, err)
		}
		if time.Now().Add(serverChangeReconnectWait).After(deadline) {
			t.Fatalf("%s not accepted within %s; last answer was 503 consumer_error: %s", what, bound, answer)
		}
		t.Logf("%s answered 503 consumer_error while its consumer group elects a leader; retrying: %s", what, answer)
		time.Sleep(serverChangeReconnectWait)
	}
}

func (s *serverChangeSoak) awaitStandInSeenBySenders(t *testing.T) {
	t.Helper()
	waitFor(t, "the senders' listener to list the stand-in with both topics and name it the role's holder", func() bool {
		status, body := callListener(t, s.via.port, http.MethodGet, "/v1/sessions", "")
		var sessions []listenerwire.SessionInfo
		if status != http.StatusOK || json.Unmarshal([]byte(body), &sessions) != nil {
			return false
		}
		listed := slices.ContainsFunc(sessions, func(info listenerwire.SessionInfo) bool {
			return info.SessionID == serverChangeSession &&
				slices.Contains(info.Topics, serverChangeTeam) && slices.Contains(info.Topics, serverChangeCaptured)
		})
		if !listed {
			return false
		}
		status, body = callListener(t, s.via.port, http.MethodGet, "/v1/roles/"+serverChangeRole, "")
		var role struct {
			Holder string `json:"holder"`
		}
		return status == http.StatusOK && json.Unmarshal([]byte(body), &role) == nil && role.Holder == serverChangeSession
	})
}

func (s *serverChangeSoak) receive(msg *natsgo.Msg) {
	if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
		if msg.Reply != "" {
			_ = msg.Respond([]byte(bus.RelayReplyDone))
		}
		return
	}
	at := time.Now()
	subject := msg.Header.Get(bus.RelayHeaderSubject)
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		s.mu.Lock()
		s.strays = append(s.strays, fmt.Sprintf("the relay frame of %s is no envelope: %v", subject, err))
		s.mu.Unlock()
		return
	}
	if envelope.PayloadSummary == "server-change late-frame plant" {
		s.mu.Lock()
		released := s.plantReleased
		s.mu.Unlock()
		if !released {
			if err := msg.Respond([]byte(bus.RelayReplyReceived)); err == nil {
				select {
				case s.plantFrame <- msg:
				default:
				}
			}
			return
		}
	}
	sequence, _ := strconv.ParseUint(msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	marker := envelope.EventID == s.marker.EventID && envelope.Topic == s.marker.Topic &&
		envelope.PayloadSummary == s.marker.PayloadSummary && subject == s.marker.Topic
	index := -1
	if !marker {
		var held bool
		index, held = s.record(envelope, subject, msg.Reply, sequence, at)
		if held {
			return
		}
	}
	for _, reply := range []string{bus.RelayReplyReceived, bus.RelayReplyDone} {
		if err := msg.Respond([]byte(reply)); err != nil {
			s.mu.Lock()
			s.replyFailures = append(s.replyFailures, fmt.Sprintf("%s to %s on %s: %v", reply, envelope.EventID, subject, err))
			s.mu.Unlock()
			return
		}
	}
	if marker {
		select {
		case s.markerDone <- sequence:
		default:
		}
	} else if index >= 0 {
		s.mu.Lock()
		s.frames[index].donePublished = true
		s.mu.Unlock()
	}
}

func (s *serverChangeSoak) record(envelope contracts.Envelope, subject, reply string, sequence uint64, at time.Time) (index int, held bool) {
	kind := slices.IndexFunc(serverChangeKinds[:], func(k struct{ name, topic string }) bool { return k.topic == envelope.Topic })
	fields := strings.Fields(envelope.PayloadSummary)
	number := -1
	if kind >= 0 && len(fields) == 3 && fields[0] == "server-change" && fields[1] == serverChangeKinds[kind].name {
		if parsed, err := strconv.Atoi(fields[2]); err == nil {
			number = parsed
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if number < 0 {
		s.strays = append(s.strays, fmt.Sprintf("frame of %s with topic %q and text %q", subject, envelope.Topic, envelope.PayloadSummary))
		return -1, false
	}
	frame := soakFrame{kind: kind, number: number, envelope: envelope, subject: subject, sequence: sequence, at: at}
	if s.holdNext != nil && kind != kindRole && sequence != 0 && reply != "" && !slices.ContainsFunc(s.frames, func(seen soakFrame) bool {
		return seen.kind == kind && seen.number == number
	}) {
		s.heldFrame = &frame
		s.holdNext <- frame
		s.holdNext = nil
	}
	s.frames = append(s.frames, frame)
	return len(s.frames) - 1, s.heldFrame != nil && s.heldFrame.kind == kind && s.heldFrame.number == number
}

func (s *serverChangeSoak) waitBeforeReconnect(_ int) time.Duration {
	s.mu.Lock()
	wait := s.reconnectWait
	s.reconnectWait = nil
	s.mu.Unlock()
	if wait != nil {
		close(wait.waiting)
		select {
		case <-wait.resume:
		case <-s.stopped:
		}
	}
	return serverChangeReconnectWait + rand.N(natsgo.DefaultReconnectJitter)
}

func (s *serverChangeSoak) onDrop(at time.Time) {
	s.mu.Lock()
	s.outages = append(s.outages, soakOutage{dropped: at})
	s.mu.Unlock()
	select {
	case s.dropped <- at:
	default:
	}
}

func (s *serverChangeSoak) onReconnect(at time.Time, server string) {
	s.mu.Lock()
	if n := len(s.outages); n > 0 && s.outages[n-1].reconnected.IsZero() {
		s.outages[n-1].reconnected = at
		s.outages[n-1].server = server
		s.heldFrame = nil
	}
	s.mu.Unlock()
	select {
	case s.reconnected <- server:
	default:
	}
}

func (s *serverChangeSoak) awaitReceived(t *testing.T, settlingFrom time.Time, first, end int) {
	t.Helper()
	settled := time.After(time.Until(settlingFrom.Add(serverChangeSettle)))
	for {
		missing := s.notReceived(first, end)
		if missing == 0 {
			return
		}
		select {
		case <-settled:
			t.Logf("the quiet window reached its settlement deadline with %d messages from the preceding interval not received", missing)
			return
		case <-time.After(serverChangeRetryDelay):
		}
	}
}

func (s *serverChangeSoak) notReceived(first, end int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	missing := 0
	for _, message := range s.messages[first:end] {
		select {
		case <-message.done:
			if message.failure != "" {
				continue
			}
		default:
			missing++
			continue
		}
		if !slices.ContainsFunc(s.frames, func(frame soakFrame) bool {
			return frame.kind == message.kind && frame.number == message.number
		}) {
			missing++
		}
	}
	return missing
}

func (s *serverChangeSoak) awaitFinalRelay(t *testing.T) {
	t.Helper()
	started := time.Now()
	if slices.ContainsFunc(s.messages, func(message *soakMessage) bool { return message.unconfirmed }) {
		// An unconfirmed publish can still store a frame after the relay marker.
		t.Logf("observing unconfirmed publishes for %s before the final relay marker", serverChangeUnconfirmedTail)
		time.Sleep(serverChangeUnconfirmedTail)
	}
	plant := newEnvelope("agent", s.marker.Topic, "server-change late-frame plant")
	if _, err := s.js.Publish(plant.Topic, marshalListenerEnvelope(t, plant), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the late-frame plant: %v", err)
	}
	ack, err := s.js.Publish(s.marker.Topic, marshalListenerEnvelope(t, s.marker), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store the final relay marker: %v", err)
	}
	sequence := testwait.Receive(t, "the stand-in to receive the final marker and publish Done", s.markerDone)
	if sequence != ack.Sequence {
		t.Fatalf("the final relay marker arrived at sequence %d, want %d", sequence, ack.Sequence)
	}
	held := testwait.Receive(t, "the first send of the late-frame plant", s.plantFrame)
	s.mu.Lock()
	s.plantReleased = true
	s.mu.Unlock()
	if err := held.Respond([]byte(bus.RelayReplyNak)); err != nil {
		t.Fatalf("request a late redelivery after the final marker: %v", err)
	}
	t.Logf("late-frame plant requested redelivery after the final marker at stream sequence %d", sequence)
	s.awaitConsumerDrained(t, sequence)
	t.Logf("final relay and receive barrier took %s through stream sequence %d", time.Since(started).Round(time.Millisecond), sequence)
}

func (s *serverChangeSoak) awaitConsumerDrained(t *testing.T, through uint64) {
	t.Helper()
	if s.consumerMissingBeforeRegistration {
		// The earlier assertion already reported that the original consumer went missing.
		return
	}
	consumer, ok := bus.SessionConsumerName(serverChangeSession)
	if !ok {
		t.Fatalf("no session consumer name for %s", serverChangeSession)
	}
	deadline := time.Now().Add(serverChangeRecovery)
	for {
		info, err := s.js.ConsumerInfo(bus.Stream, consumer)
		switch {
		case err == nil && consumerDrained(info) && info.AckFloor.Stream >= through:
			return
		case errors.Is(err, natsgo.ErrConsumerNotFound):
			t.Errorf("the stand-in's consumer %s was missing while waiting for it to drain: %v", consumer, err)
			return
		case time.Now().After(deadline):
			t.Errorf("the stand-in's consumer did not drain through the final marker at sequence %d within %s: %+v, %v",
				through, serverChangeRecovery, info, err)
			return
		}
		select {
		case <-s.stopped:
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func consumerDrained(info *natsgo.ConsumerInfo) bool {
	defaultState := info.Delivered.Stream == 0 && info.AckFloor.Stream == 0
	return !defaultState && info.NumPending == 0 && info.NumAckPending == 0
}

func (s *serverChangeSoak) registrationConsumer(t *testing.T) error {
	t.Helper()
	consumer, _ := bus.SessionConsumerName(serverChangeSession)
	_, err := s.js.ConsumerInfo(bus.Stream, consumer, natsgo.MaxWait(serverChangeConsumerRead))
	if errors.Is(err, natsgo.ErrConsumerNotFound) && !s.consumerMissingBeforeRegistration {
		t.Errorf("the stand-in's consumer %s was missing before re-registration: %v", consumer, err)
		s.consumerMissingBeforeRegistration = true
	}
	return err
}

func (s *serverChangeSoak) holdFrameBeforeDrop(t *testing.T) *soakFrame {
	t.Helper()
	next := make(chan soakFrame, 1)
	s.mu.Lock()
	s.holdNext = next
	s.mu.Unlock()
	held := testwait.Until(t, "the stand-in to receive and hold a new frame before the drop", func() (*soakFrame, bool) {
		select {
		case frame := <-next:
			return &frame, true
		default:
		}
		return nil, errors.Is(s.registrationConsumer(t), natsgo.ErrConsumerNotFound)
	})
	if held == nil {
		s.mu.Lock()
		s.holdNext, s.heldFrame = nil, nil
		s.mu.Unlock()
	}
	return held
}

func (s *serverChangeSoak) awaitUnacknowledged(t *testing.T, dropped time.Time, held *soakFrame) {
	t.Helper()
	evidence := testwait.Until(t, "a distinct message stored unseen during the outage before re-registration", func() (string, bool) {
		if s.storedUnseenSince(dropped) == nil {
			return "no stored message the stand-in has not seen since the drop", false
		}
		err := s.registrationConsumer(t)
		if s.consumerMissingBeforeRegistration {
			return "the stand-in's consumer was missing", true
		}
		if err != nil {
			return err.Error(), false
		}
		unseen := s.storedUnseenSince(dropped)
		if unseen == nil {
			return "the stand-in saw the stored message while reading the consumer", false
		}
		return fmt.Sprintf("stored and unseen %s %d, stand-in withheld all replies for %s %d at stream sequence %d",
			serverChangeKinds[unseen.kind].name, unseen.number, serverChangeKinds[held.kind].name, held.number, held.sequence), true
	})
	if !s.consumerMissingBeforeRegistration {
		t.Logf("before re-registration: %s", evidence)
	}
}

func (s *serverChangeSoak) storedUnseenSince(from time.Time) *soakMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, message := range s.messages {
		if message.kind == kindRole || !message.queuedAt.After(from) || len(message.writtenAt) == 0 {
			continue
		}
		select {
		case <-message.done:
			if message.failure == "" && !slices.ContainsFunc(s.frames, func(frame soakFrame) bool {
				return frame.kind == message.kind && frame.number == message.number
			}) {
				return message
			}
		default:
		}
	}
	return nil
}

func (s *serverChangeSoak) registerAgain(accepted chan<- struct{}) {
	for {
		status, body, err := s.call(s.holder.port, http.MethodPost, "/v1/interests/subscribe", json.RawMessage(s.registration), serverChangeAttemptTimeout, nil)
		if err == nil && status == http.StatusOK {
			answeredAt, connected := time.Now(), s.standIn.IsConnected()
			s.mu.Lock()
			s.registeredAgain.at = answeredAt
			s.registeredAgain.connected = connected
			s.mu.Unlock()
			close(accepted)
			return
		}
		s.mu.Lock()
		s.registerFailures = append(s.registerFailures, fmt.Sprintf("status %d: %s %v", status, body, err))
		s.mu.Unlock()
		select {
		case <-s.stopped:
			return
		case <-time.After(serverChangeRetryDelay):
		}
	}
}

func (s *serverChangeSoak) sendEvery(kind int, stop <-chan struct{}) {
	ticker := time.NewTicker(serverChangeSendInterval)
	defer ticker.Stop()
	for number := 1; ; number++ {
		message := &soakMessage{kind: kind, number: number, queuedAt: time.Now(), done: make(chan struct{})}
		s.mu.Lock()
		s.messages = append(s.messages, message)
		s.mu.Unlock()
		s.calls.Go(func() { s.publish(message) })
		select {
		case <-stop:
			return
		case <-s.stopped:
			return
		case <-ticker.C:
		}
	}
}

func (s *serverChangeSoak) publish(message *soakMessage) {
	defer close(message.done)
	kind := serverChangeKinds[message.kind]
	body := map[string]string{
		"source":          "agent",
		"topic":           kind.topic,
		"message":         fmt.Sprintf("server-change %s %d", kind.name, message.number),
		"idempotency_key": uuid.NewString(),
	}
	wrote := func(at time.Time) {
		s.mu.Lock()
		message.writtenAt = append(message.writtenAt, at)
		s.mu.Unlock()
	}
	for attempt := 1; attempt <= 2; attempt++ {
		status, answer, err := s.call(s.via.port, http.MethodPost, "/v1/messages/publish", body, serverChangeAttemptTimeout, wrote)
		if err != nil || status != http.StatusOK {
			message.unconfirmed = true
		}
		switch {
		case err == nil && status == http.StatusOK:
			message.failure = ""
			return
		case err == nil:
			message.failure = fmt.Sprintf("attempt %d: %d %s", attempt, status, bytes.TrimSpace(answer))
			if status < http.StatusInternalServerError {
				return
			}
		default:
			message.failure = fmt.Sprintf("attempt %d: %v", attempt, err)
		}
		if attempt == 1 {
			time.Sleep(serverChangeRetryDelay)
		}
	}
}

func (s *serverChangeSoak) call(port int, method, path string, body any, timeout time.Duration, wrote func(time.Time)) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if wrote != nil {
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				if info.Err == nil {
					wrote(time.Now())
				}
			},
		})
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(port)+path, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := s.client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return response.StatusCode, nil, err
	}
	return response.StatusCode, answer, nil
}

func (s *serverChangeSoak) quietSending(t *testing.T, settledThrough int, afterRestart bool) int {
	t.Helper()
	s.mu.Lock()
	outagesBefore := len(s.outages)
	end := len(s.messages)
	from := time.Now()
	s.mu.Unlock()
	settlingFrom := from
	if afterRestart {
		s.awaitReplicated(t)
		replicated := time.Now()
		s.holder.waitHealthy(t)
		s.sender.waitHealthy(t)
		// Preserve the catch-up prefix and its deadline from the point when the cluster is ready.
		s.mu.Lock()
		end = len(s.messages)
		settlingFrom = time.Now()
		s.mu.Unlock()
		t.Logf("waited %s for replicas and %s for listeners during the quiet window",
			replicated.Sub(from).Round(time.Millisecond), settlingFrom.Sub(replicated).Round(time.Millisecond))
	}
	time.Sleep(time.Until(from.Add(serverChangeQuiet)))
	settleStarted := time.Now()
	// Wait once for the preceding sends. The final assertion still checks all sends.
	s.awaitReceived(t, settlingFrom, settledThrough, end)
	to := time.Now()
	s.mu.Lock()
	moved := len(s.outages) != outagesBefore
	s.quiet = append(s.quiet, [2]time.Time{from, to})
	ordinal := len(s.quiet)
	var window []*soakMessage
	for _, message := range s.messages {
		if message.writtenBetween(from, to) {
			window = append(window, message)
		}
	}
	s.mu.Unlock()
	if moved || !s.standIn.IsConnected() {
		t.Fatalf("the stand-in's connection moved during a quiet window from %s to %s", from.Format(time.StampMilli), to.Format(time.StampMilli))
	}
	finished := time.After(2*serverChangeAttemptTimeout + serverChangeRetryDelay + 5*time.Second)
	for _, message := range window {
		select {
		case <-message.done:
		case <-finished:
			t.Fatalf("the %s message %d of a quiet window was still unanswered past envoy-client's two attempts", serverChangeKinds[message.kind].name, message.number)
		}
	}
	t.Logf("quiet window %d lasted %s, settled the preceding sends in %s and waited %s for HTTP completion",
		ordinal, to.Sub(from).Round(time.Millisecond), to.Sub(settleStarted).Round(time.Millisecond), time.Since(to).Round(time.Millisecond))
	return end
}

func (s *serverChangeSoak) disrupt(t *testing.T, lameDuck, registersAgain bool) {
	t.Helper()
	started := time.Now()
	s.cluster.AwaitReady(t)
	kind := "kill"
	if lameDuck {
		kind = "lame duck"
	}
	target := s.standIn.ConnectedServerName()
	member := s.cluster.Member(target)
	if !s.standIn.IsConnected() || member < 0 {
		t.Fatalf("before a %s the stand-in is on %q (connected %t), no member of the cluster", kind, target, s.standIn.IsConnected())
	}
	server := s.cluster.Servers[member]
	drain(s.dropped)
	drain(s.reconnected)
	var held *soakFrame
	if registersAgain {
		held = s.holdFrameBeforeDrop(t)
	}
	wait := &soakReconnectWait{waiting: make(chan struct{}), resume: make(chan struct{})}
	resume := sync.OnceFunc(func() { close(wait.resume) })
	defer resume()
	s.mu.Lock()
	s.reconnectWait = wait
	s.mu.Unlock()
	for i, gate := range s.gates {
		if i != member {
			gate.Close()
		}
	}
	s.gates[member].Close()
	disrupted := make(chan error, 1)
	done := make(chan struct{})
	t.Cleanup(func() {
		if !lameDuck {
			<-done
			return
		}
		testwait.Receive(t, fmt.Sprintf("the lame duck of %s to return", target), done)
	})
	go func() {
		defer close(done)
		if lameDuck {
			disrupted <- server.LameDuck()
			return
		}
		server.Stop(t)
		disrupted <- nil
	}()
	var dropped time.Time
	select {
	case dropped = <-s.dropped:
	case <-time.After(serverChangeRecovery):
		t.Fatalf("the stand-in's connection to %s did not drop within %s of its %s", target, serverChangeRecovery, kind)
	}
	var accepted chan struct{}
	if registersAgain {
		if held != nil && !held.at.Before(dropped) {
			t.Fatalf("the frame at stream sequence %d arrived at %s, want it received before the stand-in dropped at %s", held.sequence, held.at, dropped)
		}
		s.awaitUnacknowledged(t, dropped, held)
		t.Logf("the session registers again %s after its connection dropped", time.Since(dropped).Round(time.Millisecond))
		accepted = make(chan struct{})
		go s.registerAgain(accepted)
	}
	time.Sleep(time.Until(dropped.Add(serverChangeGateWindow)))
	gatesReady := time.NewTimer(serverChangeRecovery)
	defer gatesReady.Stop()
	select {
	case <-wait.waiting:
	case <-gatesReady.C:
		t.Fatalf("the stand-in did not reach its reconnect wait with all gates closed after the %s of %s", kind, target)
	}
	if accepted != nil {
		select {
		case <-accepted:
		case <-gatesReady.C:
			t.Fatal("the listener did not accept the re-registration while the stand-in was disconnected")
		}
	}
	for i, gate := range s.gates {
		if i != member {
			gate.Open()
		}
	}
	opened := time.Now()
	reconnect := time.NewTimer(serverChangeRecovery)
	defer reconnect.Stop()
	if err := s.standIn.ForceReconnect(); err != nil {
		t.Fatalf("wake the stand-in's reconnect after the %s of %s: %v", kind, target, err)
	}
	resume()
	var after string
	select {
	case after = <-s.reconnected:
	case <-reconnect.C:
		t.Fatalf("the stand-in did not reconnect within %s of its gates opening after the %s of %s", serverChangeRecovery, kind, target)
	}
	select {
	case err := <-disrupted:
		if err != nil {
			t.Fatalf("the %s of %s: %v", kind, target, err)
		}
	case <-time.After(serverChangeRecovery):
		t.Fatalf("the %s of %s did not finish within %s", kind, target, serverChangeRecovery)
	}
	stopped := time.Now()
	server.Start(t)
	s.gates[member].Open()
	restarted := time.Now()
	s.mu.Lock()
	outage := s.outages[len(s.outages)-1]
	s.disruptions = append(s.disruptions, soakDisruption{
		kind: kind, target: target, outage: outage, registersAgain: registersAgain,
		heldFrame: held,
	})
	s.mu.Unlock()
	if !outage.dropped.Equal(dropped) || outage.reconnected.IsZero() || outage.server != after {
		t.Fatalf("the %s of %s reported reconnect to %q without a matching outage after %s: %+v",
			kind, target, after, dropped.Format(time.StampMilli), outage)
	}
	t.Logf("%s of %s: the stand-in dropped at %s, reconnected to %s after %s",
		kind, target, dropped.Format(time.StampMilli), after, outage.reconnected.Sub(outage.dropped).Round(time.Millisecond))
	t.Logf("move phases for the %s of %s: before drop %s, gates open after %s, reconnect after open %s, wait for old server %s, restart %s",
		kind, target, dropped.Sub(started).Round(time.Millisecond), opened.Sub(dropped).Round(time.Millisecond),
		outage.reconnected.Sub(opened).Round(time.Millisecond), stopped.Sub(outage.reconnected).Round(time.Millisecond),
		restarted.Sub(stopped).Round(time.Millisecond))
}

func drain[T any](signal chan T) {
	select {
	case <-signal:
	default:
	}
}

func (s *serverChangeSoak) streamNames(t *testing.T) []string {
	t.Helper()
	names := []string{bus.Stream}
	for name := range s.streams.StreamNames() {
		if strings.HasPrefix(name, "KV_") {
			names = append(names, name)
		}
	}
	for _, bucket := range []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket} {
		if !slices.Contains(names, "KV_"+bucket) {
			t.Fatalf("bucket %s is not listed among the streams %v", bucket, names)
		}
	}
	return names
}

func (s *serverChangeSoak) awaitReplicated(t *testing.T) {
	t.Helper()
	if s.copied == nil {
		s.copied = s.streamNames(t)
	}
	for _, name := range s.copied {
		testnats.AwaitStreamCopies(t, s.streams, name, serverChangeReplicas)
	}
}

func (s *serverChangeSoak) assert(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	messages := slices.Clone(s.messages)
	frames := slices.Clone(s.frames)
	strays := slices.Clone(s.strays)
	disruptions := slices.Clone(s.disruptions)
	quiet := slices.Clone(s.quiet)
	t.Logf("registrations H refused %d %v, frame answers that did not go out %d %v",
		len(s.registerFailures), s.registerFailures, len(s.replyFailures), s.replyFailures)
	registeredAt, connected := s.registeredAgain.at, s.registeredAgain.connected
	s.mu.Unlock()
	if i := slices.IndexFunc(disruptions, func(d soakDisruption) bool { return d.registersAgain }); i < 0 {
		t.Error("assertion 3 (the run did what it claims): no outage included the registration sent again")
	} else if registeredAt.IsZero() {
		t.Error("assertion 3 (the run did what it claims): the listener never accepted the registration that the session sent again while it was disconnected")
	} else {
		outage := disruptions[i].outage
		if connected || !registeredAt.After(outage.dropped) || !registeredAt.Before(outage.reconnected) {
			t.Errorf("assertion 3 (the run did what it claims): the listener accepted the registration outside its outage, after %s from drop and %s before reconnect (stand-in connected %t)",
				registeredAt.Sub(outage.dropped).Round(time.Millisecond),
				outage.reconnected.Sub(registeredAt).Round(time.Millisecond), connected)
		} else {
			t.Logf("the listener accepted the registration %s after drop and %s before reconnect",
				registeredAt.Sub(outage.dropped).Round(time.Millisecond),
				outage.reconnected.Sub(registeredAt).Round(time.Millisecond))
		}
	}
	for _, stray := range strays {
		t.Errorf("the stand-in received a frame of no message the senders sent: %s", stray)
	}

	type messageID struct{ kind, number int }
	copies := map[messageID][]soakFrame{}
	for _, frame := range frames {
		id := messageID{frame.kind, frame.number}
		copies[id] = append(copies[id], frame)
	}
	for id := range copies {
		slices.SortStableFunc(copies[id], func(a, b soakFrame) int { return a.at.Compare(b.at) })
	}
	received := func(message *soakMessage) bool {
		return len(copies[messageID{message.kind, message.number}]) > 0
	}

	for kind := range kindCount {
		name := serverChangeKinds[kind].name
		var sent, receivedCount, errored, repeats int
		var longest time.Duration
		var missing, badRepeats []string
		for _, message := range messages {
			if message.kind != kind {
				continue
			}
			sent++
			if message.failure != "" {
				errored++
			}
			got := copies[messageID{kind, message.number}]
			if len(got) > 0 {
				receivedCount++
				repeats += len(got) - 1
				longest = max(longest, got[0].at.Sub(message.queuedAt))
			}
			if message.failure == "" && !received(message) {
				missing = append(missing, strconv.Itoa(message.number))
			}
			for _, repeat := range got[min(1, len(got)):] {
				first := got[0].envelope
				if repeat.envelope.EventID == first.EventID ||
					(repeat.envelope.DedupeKey == first.DedupeKey && contracts.DedupeKeyNamesTheUpstreamEvent(repeat.envelope)) {
					continue
				}
				badRepeats = append(badRepeats, fmt.Sprintf("%d (first %s %s, repeat %s %s on %s)",
					message.number, first.EventID, first.DedupeKey, repeat.envelope.EventID, repeat.envelope.DedupeKey, repeat.subject))
			}
		}
		t.Logf("%s: sent %d, received %d, errored %d, repeats %d, longest delay from queue to first receipt %s",
			name, sent, receivedCount, errored, repeats, longest.Round(time.Millisecond))
		if len(missing) > 0 {
			t.Errorf("assertion 1 (no message missing silently): %s messages %s were answered 200 and never received", name, strings.Join(missing, ", "))
		}
		if len(badRepeats) > 0 {
			t.Errorf("assertion 2 (every repeat has its first id): %s messages %s", name, strings.Join(badRepeats, "; "))
		}
	}

	kinds := map[string]int{}
	for move, disruption := range disruptions {
		kinds[disruption.kind]++
		if elapsed := disruption.outage.reconnected.Sub(disruption.outage.dropped); elapsed < serverChangeGateWindow {
			t.Errorf("assertion 3 (the run did what it claims): outage %d lasted %s, want at least %s", move+1, elapsed, serverChangeGateWindow)
		}
		if disruption.outage.server == "" || disruption.outage.server == disruption.target {
			t.Errorf("assertion 3 (the run did what it claims): after the %s of %s the stand-in reconnected to %q, not another server", disruption.kind, disruption.target, disruption.outage.server)
		}
		if held := disruption.heldFrame; held != nil {
			redelivered := slices.ContainsFunc(copies[messageID{held.kind, held.number}], func(frame soakFrame) bool {
				return frame.completedReplayOf(held, disruption.outage.reconnected)
			})
			if redelivered {
				t.Logf("the frame held at stream sequence %d arrived again after reconnect and published Done", held.sequence)
			} else {
				t.Errorf("assertion 3 (the run did what it claims): no replay of the frame held at stream sequence %d published Done after reconnect", held.sequence)
			}
		}
	}
	for _, kind := range []string{"lame duck", "kill"} {
		if kinds[kind] < serverChangeDisruptionsOfEachKind {
			t.Errorf("assertion 3 (the run did what it claims): %d disruptions by %s, want at least %d", kinds[kind], kind, serverChangeDisruptionsOfEachKind)
		}
	}
	sentBetween := func(kind int, from, to time.Time) []*soakMessage {
		s.mu.Lock()
		defer s.mu.Unlock()
		var sent []*soakMessage
		for _, message := range messages {
			if message.kind == kind && message.writtenBetween(from, to) {
				sent = append(sent, message)
			}
		}
		return sent
	}
	for _, disruption := range disruptions {
		for kind := range kindCount {
			sent := sentBetween(kind, disruption.outage.dropped, disruption.outage.reconnected)
			t.Logf("%d %s messages sent while the %s of %s kept the stand-in disconnected", len(sent), serverChangeKinds[kind].name, disruption.kind, disruption.target)
			if len(sent) == 0 {
				t.Errorf("assertion 3 (the run did what it claims): no %s message was sent while the %s of %s kept the stand-in disconnected", serverChangeKinds[kind].name, disruption.kind, disruption.target)
			}
		}
	}

	for n, window := range quiet {
		for kind := range kindCount {
			sent := sentBetween(kind, window[0], window[1])
			t.Logf("%d %s messages sent in quiet window %d", len(sent), serverChangeKinds[kind].name, n+1)
			if len(sent) == 0 {
				t.Errorf("assertion 4 (liveness): no %s message was sent in quiet window %d", serverChangeKinds[kind].name, n+1)
			}
			var dead []string
			for _, message := range sent {
				switch {
				case message.failure != "":
					dead = append(dead, fmt.Sprintf("%d (%s)", message.number, message.failure))
				case !received(message):
					dead = append(dead, fmt.Sprintf("%d (answered 200, never received)", message.number))
				}
			}
			if len(dead) > 0 {
				t.Errorf("assertion 4 (liveness): %s messages sent in quiet window %d were not answered 200 and received: %s", serverChangeKinds[kind].name, n+1, strings.Join(dead, "; "))
			}
		}
	}
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
