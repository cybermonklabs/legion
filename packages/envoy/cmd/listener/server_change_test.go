//go:build serverchange

// The acceptance soak of INFRA-547: a message sent through an Envoy listener's POST
// /v1/messages/publish reaches its recipient, or its sender gets an error, while the NATS servers
// of the hub change under the recipient. It runs the real envoy-listener binary twice, the holder's
// listener and the sender's, over a three-server cluster in this process (testnats.StartCluster),
// and a session stand-in that holds its own NATS connection, as an Oh My Pi or Claude Code session
// does, through gates (testnats.StartGate) the test can close. The stand-in takes every message
// from the relay of its own session consumer (bus.DeliverSubject), as a session in consumer
// delivery does, and answers each frame received and done; it holds no subscription of its own on
// any topic. While three senders publish a role message, a team topic message and a WhatsApp topic
// message every 250 ms for at least a minute, it moves the stand-in to another server by a
// lame-duck shutdown or a forced kill of the server it is on, holding it off the hub until the
// senders' listener has handled a message of each kind made after its drop.
//
// Every assertion reads which of two events came first from the soak's own order (next), a
// sequence that each message's making, each answer, each received copy, each request line read and
// each connection event takes under the soak's lock, never from a clock.
//
// Its own build tag, and its own CI job (listener-server-change), because one run sends for a
// minute and then waits out each server's restart and the JetStream catch-up after it, time the
// package's other CI runs should not carry: envoy-go-race runs cmd/listener's untagged tests under
// -race and a 30-minute -timeout, and envoy-go runs only the package's natslive tests, its unit
// step leaving the package to the race job.

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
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

	// serverChangeSendInterval is how often each sender sends one numbered message, on a ticker of
	// the wall clock: the load the soak puts on the route, which no assertion reads.
	serverChangeSendInterval = 250 * time.Millisecond
	// serverChangeMinimumSending is the least time the senders send for, as the spec asks.
	serverChangeMinimumSending = time.Minute
	// serverChangeMinimumSends is that minute counted in sends, the least number of messages each
	// sender makes: a sender makes its first message at once and each next one a tick of at least
	// serverChangeSendInterval later, so it makes the last of these a minute or more after its start.
	serverChangeMinimumSends = int(serverChangeMinimumSending/serverChangeSendInterval) + 1
	// serverChangeDisruptionsOfEachKind is the least number of lame ducks, and of kills, a run makes.
	serverChangeDisruptionsOfEachKind = 2
	// serverChangeReconnectWait is a plugin's 2 s reconnect wait (reconnectTimeWait in
	// packages/pi-envoy/extensions/envoy.ts), which the stand-in keeps as nats.go's pace between
	// its reconnect attempts.
	serverChangeReconnectWait = 2 * time.Second
	// serverChangeQuietSends is how many messages of each kind a quiet phase takes, after each
	// recovery and before the first disruption, every one of which must be answered 200 and
	// received (assertion 4): the plan's 3 s of quiet sending, counted in sends of
	// serverChangeSendInterval.
	serverChangeQuietSends = 12
	// serverChangeTail is how long the run holds, once every message answered 200 has reached the
	// stand-in, for the copies that can still come after it (serverChangeTailWhy).
	serverChangeTail = 5 * time.Second
	// serverChangeHeartbeat is how often the stand-in registers again, as a plugin heartbeats.
	serverChangeHeartbeat = 30 * time.Second

	// serverChangeAttemptTimeout and serverChangeRetryDelay are envoy-client's publish attempt and
	// the wait before its one retry (contracts.ListenerCallTimeout and
	// contracts.ListenerCallRetryDelay, generated from LISTENER_CALL_TIMEOUT_MS and
	// LISTENER_CALL_RETRY_DELAY_MS in packages/contracts).
	serverChangeAttemptTimeout = contracts.ListenerCallTimeout
	serverChangeRetryDelay     = contracts.ListenerCallRetryDelay
)

// serverChangeTailWhy is why the run holds serverChangeTail once every message answered 200 has
// reached the stand-in, the one span of the soak, for assertion 2 and the strays.
const serverChangeTailWhy = "the relay can still send a repeat of a message whose acknowledgement an outage lost, " +
	"at its next restart at the ack floor, and a copy of a message whose sender was answered an error, and assertion 2 " +
	"and the strays read every copy: no state read reaches them, since a read of the stand-in's consumer while the " +
	"relay creates it again can answer it drained; synctest does not reach the listener processes; and no later " +
	"marker does, since a restart that sends again from below the ack floor can come after any marker's receipt"

// The three kinds of message a run sends, one sender each, indexing serverChangeKinds.
const (
	kindRole = iota
	kindTeam
	kindCaptured
	kindCount
)

// serverChangeKinds names each kind and the topic its sender publishes to: a role topic the
// stand-in holds, whose lane takes core NATS and whose forward the listener stores on the
// holder's agent subject (startRoleForward); a team topic, the one namespace an agent names
// itself; and a WhatsApp topic, a stream subject of its own beside the team topic. The publish
// route refuses GitHub's lane and Dispatch's lane by name, so the third kind is on neither. The
// stream stores the last two under the topic itself, and the stand-in's consumer filters on both,
// so every kind reaches it through the relay of that consumer and none through a subscription of
// its own.
var serverChangeKinds = [kindCount]struct{ name, topic string }{
	{"role", contracts.RoleTopicPrefix + serverChangeRole},
	{"team", serverChangeTeam},
	{"captured", serverChangeCaptured},
}

// soakID names one numbered message of one kind.
type soakID struct{ kind, number int }

// soakMessage is one numbered message a sender sent, as one envoy-client publish call: a first
// attempt and, on a 5xx or a transport error, one retry under the same idempotency key.
type soakMessage struct {
	kind, number int
	// made is the message's place in the soak's order, taken as its record is appended and before
	// the goroutine that sends it starts: a message made after a drop mark was sent after that
	// drop, and a retry of a message made before it, which publish sends under the same
	// idempotency key, is never one made after it.
	made uint64
	// done closes once the call has its outcome; failure is written before it closes.
	done chan struct{}
	// failure is what the sender was told when the call failed, its retry included: an HTTP status
	// and body, or a transport error. It is "" for a call answered 200. It is the sender's final
	// outcome, which assertions 1 and 4 read.
	failure string
	// answers is each HTTP answer the call's attempts drew, 200 or an explicit error status, at its
	// place in the soak's order, appended under mu as it arrives and kept: a retry that then ends
	// in a transport error erases none. A transport error is no answer.
	answers []soakAnswer
}

// id is the message's kind and number.
func (m *soakMessage) id() soakID {
	return soakID{m.kind, m.number}
}

// soakAnswer is one HTTP answer of the senders' listener to an attempt of a publish call. The
// listener answers only once its handling of the request has ended, so the answer places that
// handling before the answer's own place in the soak's order.
type soakAnswer struct {
	status int
	order  uint64
}

// soakFrame is one copy of a message the stand-in received, as a frame on its relay subject.
type soakFrame struct {
	id       soakID
	envelope contracts.Envelope
	subject  string
	// order is the copy's place in the soak's order, taken as the copy is recorded: assertion 2
	// reads which copy of a message came first from it.
	order uint64
}

// soakRequestLine is the senders' listener's own request line for one numbered message, the
// "listener publish" line its publish route writes when the handler ends (requestRecord.write),
// whatever it answered: so it shows that the listener handled the message even when its answer
// never reached the sender.
type soakRequestLine struct {
	outcome string
	status  int
	// observed is the line's place in the soak's order, taken when the soak first read the line.
	// The soak reads the listener's output only while a disruption holds the stand-in's gates
	// closed (awaitHandled).
	observed uint64
}

// soakOutage is one time the stand-in's connection was down: its drop and its reconnect, each a
// place in the soak's order, and the server it reconnected to.
type soakOutage struct {
	dropMark, reconnectMark uint64
	server                  string
	// droppedAt and reconnectedAt are the drop and the reconnect on the wall clock, for the log
	// alone, which a reader matches against the listeners' own timestamped lines. No assertion
	// reads them.
	droppedAt, reconnectedAt time.Time
}

// soakDisruption is one lame duck or kill of the server the stand-in was on (target), and the
// outage it caused the stand-in.
type soakDisruption struct {
	kind   string
	target string
	outage soakOutage
}

// serverChangeSoak is one run: the cluster, the two listeners, the stand-in's gates and connection,
// and everything the run records for its assertions.
type serverChangeSoak struct {
	cluster *testnats.Cluster
	holder  *listenerProcess
	sender  *listenerProcess
	// via is the listener the senders publish through, S or H as the run's serverChangeRun says.
	via     *listenerProcess
	gates   []*testnats.Gate
	standIn *natsgo.Conn
	// js reads the stream and buckets' cluster state on a connection of the test's own.
	js     natsgo.JetStreamContext
	client *http.Client
	// stopped closes when the test ends, so no background loop outlives it.
	stopped chan struct{}

	// dropped and reconnected carry the stand-in's connection events to the disruption waiting for
	// them, the drop as its place in the soak's order; each holds one, and a disruption empties
	// both before it starts.
	dropped     chan uint64
	reconnected chan string
	calls       sync.WaitGroup
	// outputRead is how much of the senders' listener's output the soak has read for request lines
	// (readRequestLines). Only the test's goroutine reads or writes it.
	outputRead int

	mu sync.Mutex
	// order is the last place the soak gave in its own order (next).
	order uint64
	// messages are in the order they were made: each takes its place (made) and is appended in one
	// hold of mu (sendEvery).
	messages []*soakMessage
	frames   []soakFrame
	// received is each message of which the stand-in has received a copy (record).
	received     map[soakID]bool
	requestLines map[soakID]soakRequestLine
	strays       []string
	outages      []soakOutage
	disruptions  []soakDisruption
	// quiet is each quiet phase's messages, for assertion 4.
	quiet             [][]*soakMessage
	heartbeatFailures []string
	replyFailures     []string
}

// next is the soak's next place in its own order, which the making of a message, an answer, a
// received copy, a request line read, a drop and a reconnect each take; the caller holds mu.
func (s *serverChangeSoak) next() uint64 {
	s.order++
	return s.order
}

// serverChangeRun is one way TestServerChange runs: whether the senders publish through the
// holder's listener H rather than the sender's S.
type serverChangeRun struct {
	name              string
	sendThroughHolder bool
}

// TestServerChange is the acceptance test of INFRA-547 (plan section "The acceptance test"). The
// stand-in registers through the holder's listener H and claims the role there. Each disruption
// closes the stand-in's gates, lame-ducks or kills the server it is on, holds the gates closed
// until the senders' listener has handled a message of each kind made after the stand-in's
// connection dropped, opens them, restarts the server, and waits for the cluster to be whole again
// before a quiet phase of serverChangeQuietSends messages of each kind. The assertions then say,
// by kind and message number, that no message was lost without its sender's error, that each
// repeat carried its first copy's id, that the run did the moves it claims, and that the route
// stays live when nothing moves.
//
// It runs twice, once through each listener: through the sender's listener S, so every message
// crosses the hub, and through the holder's listener H, so the publish route runs on the machine
// the stand-in registered through.
func TestServerChange(t *testing.T) {
	t.Parallel()
	runs := []serverChangeRun{
		{name: "senders through S"},
		{name: "senders through H", sendThroughHolder: true},
	}
	for _, run := range runs {
		t.Run(run.name, func(t *testing.T) { runServerChange(t, run) })
	}
}

// runServerChange is one run of TestServerChange: the cluster, both listeners started with run's
// environment, the stand-in, at least a minute of sending through the listener run names with at
// least two disruptions of each kind, and the assertions.
func runServerChange(t *testing.T, run serverChangeRun) {
	cluster := testnats.StartCluster(t, 3)
	binary := cmdtest.Build(t, "envoy-listener")
	urls := cluster.URLs()
	env := []string{"ENVOY_NATS_REPLICAS=" + strconv.Itoa(serverChangeReplicas)}
	// Each listener lists the members in another order, so the two do not start on one member.
	holder := startListenerProcess(t, binary, strings.Join([]string{urls[0], urls[1], urls[2]}, ","), "holder-host", env...)
	holder.waitHealthy(t)
	sender := startListenerProcess(t, binary, strings.Join([]string{urls[2], urls[0], urls[1]}, ","), "sender-host", env...)
	sender.waitHealthy(t)
	via := sender
	if run.sendThroughHolder {
		via = holder
	}

	checks := connectUntil(t, "the test's own connection to the cluster", cluster.URL(),
		natsgo.Timeout(time.Second), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond))
	t.Cleanup(checks.Close)
	js, err := checks.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the test's own client: %v", err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 64
	s := &serverChangeSoak{
		cluster:      cluster,
		holder:       holder,
		sender:       sender,
		via:          via,
		js:           js,
		client:       &http.Client{Transport: transport},
		stopped:      make(chan struct{}),
		dropped:      make(chan uint64, 1),
		reconnected:  make(chan string, 1),
		received:     map[soakID]bool{},
		requestLines: map[soakID]soakRequestLine{},
	}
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
	for kind := range kindCount {
		senders.Go(func() { s.sendEvery(kind, stopSending) })
	}
	s.quietSending(t)
	disruptions := map[bool]int{}
	for round := 0; s.fewestMade() < serverChangeMinimumSends ||
		disruptions[true] < serverChangeDisruptionsOfEachKind || disruptions[false] < serverChangeDisruptionsOfEachKind; round++ {
		lameDuck := round%2 == 0
		s.disrupt(t, lameDuck)
		disruptions[lameDuck]++
		s.quietSending(t)
	}
	close(stopSending)
	testwait.Returns(t, "the three senders to stop", senders.Wait)
	// Each call ends at its last attempt's answer or at envoy-client's attempt timeout, which call
	// sets as envoy-client does.
	testwait.Returns(t, "every publish call to have its outcome", s.calls.Wait)
	s.awaitDelivered(t)
	testwait.Span(t, serverChangeTail, serverChangeTailWhy)
	stop()

	t.Logf("sent through %d disruptions", len(s.disruptions))
	s.assert(t)
}

// connectUntil connects to urls with options, connecting again through the shared wait
// (testwait.Until) until a connect succeeds, and fails the test naming what, with the last
// connect's error, when none has by the wait's end. The connect timeout among options bounds one
// try's dial and handshake, and so only paces the tries: no verdict reads it.
func connectUntil(t *testing.T, what, urls string, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	var conn *natsgo.Conn
	testwait.Until(t, what, func() (string, bool) {
		var err error
		conn, err = natsgo.Connect(urls, options...)
		if err != nil {
			return err.Error(), false
		}
		return "", true
	})
	return conn
}

// startStandIn connects the session stand-in through one gate per member, subscribes it to the
// relay subject of its own session consumer and to nothing else, registers it through H in
// consumer delivery with the topics it follows, claims the role there, and starts its heartbeat.
// Its consumer is created by that registration, and H's relay of it is the only way a message
// reaches it.
func (s *serverChangeSoak) startStandIn(t *testing.T) {
	t.Helper()
	gateURLs := make([]string, len(s.cluster.Servers))
	for i, server := range s.cluster.Servers {
		gate := testnats.StartGate(t, server)
		s.gates = append(s.gates, gate)
		gateURLs[i] = gate.URL()
	}
	conn := connectUntil(t, "the stand-in's connection through its gates", strings.Join(gateURLs, ","),
		natsgo.Name("server-change stand-in"),
		natsgo.Timeout(time.Second),
		natsgo.MaxReconnects(-1),
		natsgo.ReconnectWait(serverChangeReconnectWait),
		natsgo.DisconnectErrHandler(func(*natsgo.Conn, error) { s.onDrop() }),
		natsgo.ReconnectHandler(func(c *natsgo.Conn) { s.onReconnect(c.ConnectedServerName()) }),
	)
	t.Cleanup(conn.Close)
	s.standIn = conn
	agentSubject := contracts.LegacyAgentSubject(serverChangeSession)
	if _, err := conn.Subscribe(bus.DeliverSubject(serverChangeSession), s.receive); err != nil {
		t.Fatalf("the stand-in subscribe its relay subject: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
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
	postListener(t, s.holder.port, "/v1/interests/subscribe", string(registration))
	postListener(t, s.holder.port, "/v1/roles/set", `{"session_id":"`+serverChangeSession+`","role":"`+serverChangeRole+`"}`)
	go s.heartbeat(registration)
}

// awaitStandInSeenBySenders waits until the listener the senders call (via) lists the stand-in
// with both topics and names it the role's holder, so the first message is not refused for a
// registration that listener has not read yet.
func (s *serverChangeSoak) awaitStandInSeenBySenders(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the senders' listener to list the stand-in with both topics and name it the role's holder", func() (string, bool) {
		status, body := callListener(t, s.via.port, http.MethodGet, "/v1/sessions", "")
		var sessions []listenerwire.SessionInfo
		if status != http.StatusOK || json.Unmarshal([]byte(body), &sessions) != nil {
			return fmt.Sprintf("/v1/sessions answered %d %s", status, body), false
		}
		listed := slices.ContainsFunc(sessions, func(info listenerwire.SessionInfo) bool {
			return info.SessionID == serverChangeSession &&
				slices.Contains(info.Topics, serverChangeTeam) && slices.Contains(info.Topics, serverChangeCaptured)
		})
		if !listed {
			return fmt.Sprintf("/v1/sessions lists no %s with both topics: %s", serverChangeSession, body), false
		}
		status, body = callListener(t, s.via.port, http.MethodGet, "/v1/roles/"+serverChangeRole, "")
		var role struct {
			Holder string `json:"holder"`
		}
		if status != http.StatusOK || json.Unmarshal([]byte(body), &role) != nil || role.Holder != serverChangeSession {
			return fmt.Sprintf("/v1/roles/%s answered %d %s", serverChangeRole, status, body), false
		}
		return "", true
	})
}

// receive is the stand-in's handler on its relay subject: it answers the frame received and then
// done, as a session that wrote the message does, and records the copy. The answer goes out from
// the handler itself, so a stand-in whose connection is up never keeps the relay waiting
// relayReceiptWait for a receipt. The send route's connection probe (bus.ConnectionProbeHeader)
// is no frame: it is answered done before anything is decoded, as a plugin answers it, and is
// neither recorded nor a stray.
func (s *serverChangeSoak) receive(msg *natsgo.Msg) {
	if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
		if msg.Reply != "" {
			// A probe answer that does not go out reads as the probe's silence, which is
			// connected too, so it is no failure of the soak's.
			_ = msg.Respond([]byte(relayReplyDone))
		}
		return
	}
	subject := msg.Header.Get(relayHeaderSubject)
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		s.mu.Lock()
		s.strays = append(s.strays, fmt.Sprintf("the relay frame of %s is no envelope: %v", subject, err))
		s.mu.Unlock()
		return
	}
	for _, reply := range []string{relayReplyReceived, relayReplyDone} {
		// An answer that does not go out leaves the message unacknowledged, and the relay's next
		// restart at the ack floor sends it again; it is counted, not a failure of its own.
		if err := msg.Respond([]byte(reply)); err != nil {
			s.mu.Lock()
			s.replyFailures = append(s.replyFailures, fmt.Sprintf("%s to %s on %s: %v", reply, envelope.EventID, subject, err))
			s.mu.Unlock()
			break
		}
	}
	s.record(envelope, subject)
}

// record files one received copy under the message it is, read from its topic and its message
// text, at its place in the soak's order; a frame that names no message of its topic's kind is a
// stray, which the run reports.
func (s *serverChangeSoak) record(envelope contracts.Envelope, subject string) {
	id, ok := soakMessageOf(envelope.PayloadSummary)
	ok = ok && serverChangeKinds[id.kind].topic == envelope.Topic
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok {
		s.strays = append(s.strays, fmt.Sprintf("frame of %s with topic %q and text %q", subject, envelope.Topic, envelope.PayloadSummary))
		return
	}
	s.frames = append(s.frames, soakFrame{id: id, envelope: envelope, subject: subject, order: s.next()})
	s.received[id] = true
}

// soakMessageText is the text of message number of kind, as its sender writes it and the listener
// records it as the envelope's payload summary.
func soakMessageText(kind, number int) string {
	return fmt.Sprintf("server-change %s %d", serverChangeKinds[kind].name, number)
}

// soakMessageOf reads which numbered message text names: exactly soakMessageText's text for one of
// the run's kinds and a number not below zero. Any other text names none.
func soakMessageOf(text string) (soakID, bool) {
	fields := strings.Split(text, " ")
	if len(fields) != 3 || fields[0] != "server-change" {
		return soakID{}, false
	}
	kind := slices.IndexFunc(serverChangeKinds[:], func(k struct{ name, topic string }) bool { return k.name == fields[1] })
	number, err := strconv.Atoi(fields[2])
	if kind < 0 || err != nil || number < 0 || text != soakMessageText(kind, number) {
		return soakID{}, false
	}
	return soakID{kind, number}, true
}

// requestLinesIn reads text, whole lines of a listener's output, as the soak's reader of the
// listener's request lines, and calls found with each line that is one: a JSON object whose msg is
// "listener publish", whose payload_summary is exactly a soak message's text (soakMessageOf), and
// whose status is a whole number. Every other line, one that is not JSON among them, is passed
// over. It follows the reader of dispatch://INFRA-6345/artifact/request-fixtures-md, version 1,
// and its rows Q1 to Q6: a line the listener answered with an error status counts, and a line of
// another number or another kind is not a line of the message asked about.
func requestLinesIn(text string, found func(soakID, soakRequestLine)) {
	for line := range strings.Lines(text) {
		var record struct {
			Msg            string `json:"msg"`
			PayloadSummary string `json:"payload_summary"`
			Outcome        string `json:"outcome"`
			Status         *int   `json:"status"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.Msg != "listener publish" || record.Status == nil {
			continue
		}
		if id, ok := soakMessageOf(record.PayloadSummary); ok {
			found(id, soakRequestLine{outcome: record.Outcome, status: *record.Status})
		}
	}
}

// readRequestLines reads the senders' listener's output written since its last read, up to its
// last whole line, and keeps each request line of a soak message it finds, the first for each
// message, at its place in the soak's order.
func (s *serverChangeSoak) readRequestLines() {
	output := s.via.Output.String()
	end := strings.LastIndexByte(output, '\n') + 1
	if end <= s.outputRead {
		return
	}
	fresh := output[s.outputRead:end]
	s.outputRead = end
	s.mu.Lock()
	defer s.mu.Unlock()
	requestLinesIn(fresh, func(id soakID, line soakRequestLine) {
		if _, kept := s.requestLines[id]; !kept {
			line.observed = s.next()
			s.requestLines[id] = line
		}
	})
}

// handledLocked is the first place in the soak's order at which the soak saw that the senders'
// listener had handled message: the first of its answers, or the listener's request line for it
// when the soak read that line first. It is false for a message the soak has seen neither for. The
// caller holds mu.
func (s *serverChangeSoak) handledLocked(message *soakMessage) (uint64, bool) {
	var first uint64
	if len(message.answers) > 0 {
		first = message.answers[0].order
	}
	if line, ok := s.requestLines[message.id()]; ok && (first == 0 || line.observed < first) {
		first = line.observed
	}
	return first, first != 0
}

// onDrop records the stand-in's connection going down at its place in the soak's order, and tells
// a waiting disruption that place.
func (s *serverChangeSoak) onDrop() {
	s.mu.Lock()
	mark := s.next()
	s.outages = append(s.outages, soakOutage{dropMark: mark, droppedAt: time.Now()})
	s.mu.Unlock()
	select {
	case s.dropped <- mark:
	default:
	}
}

// onReconnect records where the stand-in's connection came back, at its place in the soak's order,
// and tells a waiting disruption. It asks the listener for nothing: the relay of the stand-in's
// consumer restarts at its ack floor on its own and sends every message the stand-in has not
// answered.
func (s *serverChangeSoak) onReconnect(server string) {
	s.mu.Lock()
	if n := len(s.outages); n > 0 && s.outages[n-1].reconnectMark == 0 {
		s.outages[n-1].reconnectMark = s.next()
		s.outages[n-1].reconnectedAt = time.Now()
		s.outages[n-1].server = server
	}
	s.mu.Unlock()
	select {
	case s.reconnected <- server:
	default:
	}
}

// unreceived names each of messages whose sender was answered 200 and of which the stand-in has
// received no copy yet, by kind and number, and is "" when there is none. Each message's call has
// its outcome, so its failure is final.
func (s *serverChangeSoak) unreceived(messages []*soakMessage) string {
	var missing []string
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, message := range messages {
		if message.failure == "" && !s.received[message.id()] {
			missing = append(missing, fmt.Sprintf("%s %d", serverChangeKinds[message.kind].name, message.number))
		}
	}
	return strings.Join(missing, ", ")
}

// awaitDelivered waits, through the shared wait, until every message whose sender was answered 200
// has reached the stand-in, which assertion 1 then requires. The relay of the stand-in's consumer
// sends such a message once it has restarted at its ack floor after an outage, after its own pause
// (relayPauseFirst, doubling to relayPauseMax), or once it notices that a pull it sent was lost
// with a killed server, at twice sessionPullHeartbeat. The wait reads the copies the stand-in
// received, never the consumer's state: a read of the consumer while the relay creates it again
// can answer no pending and no unacknowledged message, as a drained consumer does, and in job
// 141042429291 the assertions ran after a read that answered so with eight copies still to come.
// A message answered 200 that never comes fails the wait, naming it.
func (s *serverChangeSoak) awaitDelivered(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	messages := slices.Clone(s.messages)
	s.mu.Unlock()
	testwait.Until(t, "every message answered 200 to reach the stand-in", func() (string, bool) {
		missing := s.unreceived(messages)
		return missing, missing == ""
	})
}

// heartbeat registers the stand-in again through H every serverChangeHeartbeat, as a plugin keeps
// its session and its role claim live. Its ticker of the wall clock paces load that no assertion
// reads. A heartbeat H refuses while the hub moves is recorded and logged, not fatal: the session
// stays registered for minutes past a missed one.
func (s *serverChangeSoak) heartbeat(registration []byte) {
	ticker := time.NewTicker(serverChangeHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopped:
			return
		case <-ticker.C:
		}
		status, body, err := s.call(s.holder.port, http.MethodPost, "/v1/interests/subscribe", json.RawMessage(registration), serverChangeAttemptTimeout)
		if err != nil || status != http.StatusOK {
			s.mu.Lock()
			s.heartbeatFailures = append(s.heartbeatFailures, fmt.Sprintf("status %d: %s %v", status, body, err))
			s.mu.Unlock()
		}
	}
}

// sendEvery sends one numbered message of kind every serverChangeSendInterval until stop closes or
// the test ends, each call on its own goroutine as envoy-client's callers make them. Its ticker of
// the wall clock paces the load the soak puts on the route: no assertion reads when a message was
// made, only its place in the soak's order.
func (s *serverChangeSoak) sendEvery(kind int, stop <-chan struct{}) {
	ticker := time.NewTicker(serverChangeSendInterval)
	defer ticker.Stop()
	for number := 1; ; number++ {
		message := &soakMessage{kind: kind, number: number, done: make(chan struct{})}
		s.mu.Lock()
		message.made = s.next()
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

// fewestMade is the fewest messages any one sender has made so far.
func (s *serverChangeSoak) fewestMade() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var made [kindCount]int
	for _, message := range s.messages {
		made[message.kind]++
	}
	return slices.Min(made[:])
}

// publish sends message through the senders' listener's POST /v1/messages/publish (via) as
// envoy-client's publish does: a UUID idempotency key, a 5 s timeout per attempt, and one retry
// after 250 ms with the same key on a 5xx or a transport error. Any other answer than 200 from the
// last attempt is the sender's error. The timeout and the delay are envoy-client's own, so the
// sender is told what a session's sender would be. Each HTTP answer an attempt draws is kept, at
// its place in the soak's order, as it arrives.
func (s *serverChangeSoak) publish(message *soakMessage) {
	defer close(message.done)
	body := map[string]string{
		"source":          "agent",
		"topic":           serverChangeKinds[message.kind].topic,
		"message":         soakMessageText(message.kind, message.number),
		"idempotency_key": uuid.NewString(),
	}
	for attempt := 1; attempt <= 2; attempt++ {
		status, answer, err := s.call(s.via.port, http.MethodPost, "/v1/messages/publish", body, serverChangeAttemptTimeout)
		if err == nil {
			s.mu.Lock()
			message.answers = append(message.answers, soakAnswer{status: status, order: s.next()})
			s.mu.Unlock()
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

// call sends one request to a listener's /v1 as the test's shared-token caller, bounded by timeout,
// and returns its status and body, or the transport error. Unlike callListener it fails no test, so
// the senders, the heartbeat and the sweeper call it from their own goroutines and count a failure
// as an outcome.
func (s *serverChangeSoak) call(port int, method, path string, body any, timeout time.Duration) (int, []byte, error) {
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

// quietSending is a quiet phase, with nothing moving: it takes the next serverChangeQuietSends
// messages of each kind the senders make, waits for each one's answer and for the receipt of each
// one answered 200, and records the phase for assertion 4, which requires both of every message
// of it; the waits also keep the next disruption from cutting one of them short. It fails the run
// when the stand-in's connection moved during the phase, a drop the soak recorded or a connection
// down at its end, since the phase would then not be quiet.
func (s *serverChangeSoak) quietSending(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	outagesBefore := len(s.outages)
	start := s.next()
	s.mu.Unlock()
	var phase []*soakMessage
	testwait.Until(t, fmt.Sprintf("the senders to make %d messages of each kind for a quiet phase", serverChangeQuietSends), func() (string, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		phase = phase[:0]
		var made [kindCount]int
		// The messages are in the order they were made, so the ones made after start run from the
		// first of them to the end.
		after := sort.Search(len(s.messages), func(i int) bool { return s.messages[i].made > start })
		for _, message := range s.messages[after:] {
			if made[message.kind] < serverChangeQuietSends {
				made[message.kind]++
				phase = append(phase, message)
			}
		}
		return fmt.Sprintf("made role %d, team %d, captured %d", made[kindRole], made[kindTeam], made[kindCaptured]),
			len(phase) == kindCount*serverChangeQuietSends
	})
	for _, message := range phase {
		testwait.Receive(t, fmt.Sprintf("the answer to the %s message %d of a quiet phase", serverChangeKinds[message.kind].name, message.number), message.done)
	}
	testwait.Until(t, "every message of a quiet phase answered 200 to reach the stand-in", func() (string, bool) {
		missing := s.unreceived(phase)
		return missing, missing == ""
	})
	s.mu.Lock()
	outagesAfter := len(s.outages)
	s.quiet = append(s.quiet, phase)
	s.mu.Unlock()
	if connected := s.standIn.IsConnected(); outagesAfter != outagesBefore || !connected {
		t.Fatalf("the stand-in's connection moved during a quiet phase: %d drops recorded at its start, %d at its end, connected at its end %t",
			outagesBefore, outagesAfter, connected)
	}
}

// disrupt moves the stand-in off the server it is connected to by a lame duck or a kill of that
// server. Its gates close first, so it cannot reconnect at once; they stay closed after its
// connection drops until the senders' listener has handled a message of each kind made after the
// drop (awaitHandled); once it has reconnected elsewhere the server starts again, and disrupt
// returns when the meta group, the stream and every bucket are whole again (three current
// replicas) and both listeners report healthy. The lame duck, the kill and the restart are the
// real servers' own, which no clock of the test reaches.
func (s *serverChangeSoak) disrupt(t *testing.T, lameDuck bool) {
	t.Helper()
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
	for _, gate := range s.gates {
		gate.Close()
	}
	// The disruption runs on its own goroutine, since the stand-in's drop is awaited meanwhile, and
	// reports its outcome here: testing allows FailNow only on the test's goroutine.
	disrupted := make(chan error, 1)
	go func() {
		if lameDuck {
			disrupted <- server.LameDuck()
			return
		}
		server.Stop(t)
		disrupted <- nil
	}()
	dropMark := testwait.Receive(t, fmt.Sprintf("the stand-in's connection to %s to drop after its %s", target, kind), s.dropped)
	s.awaitHandled(t, dropMark)
	for _, gate := range s.gates {
		gate.Open()
	}
	after := testwait.Receive(t, fmt.Sprintf("the stand-in to reconnect once its gates opened after the %s of %s", kind, target), s.reconnected)
	if err := testwait.Receive(t, fmt.Sprintf("the %s of %s to finish", kind, target), disrupted); err != nil {
		t.Fatalf("the %s of %s: %v", kind, target, err)
	}
	server.Start(t)
	s.cluster.AwaitReady(t)
	s.awaitReplicated(t)
	s.holder.waitHealthy(t)
	s.sender.waitHealthy(t)
	s.mu.Lock()
	outage := s.outages[len(s.outages)-1]
	s.disruptions = append(s.disruptions, soakDisruption{kind: kind, target: target, outage: outage})
	s.mu.Unlock()
	t.Logf("%s of %s: the stand-in dropped at %s, reconnected to %s after %s",
		kind, target, outage.droppedAt.Format(time.StampMilli), after, outage.reconnectedAt.Sub(outage.droppedAt).Round(time.Millisecond))
}

// awaitHandled holds a disruption's gates closed after the stand-in's drop at dropMark: it waits,
// through the shared wait, until for each kind the senders' listener has handled a message made
// after the drop, as one of the message's answers (200 or an explicit error status) or the
// listener's own request line for it shows. The listener answers only once its handling of a
// request has ended, after its own publish attempt to the bus for a 200 (publishHandler), and
// writes its request line then, so either places that handling while the gates are closed and so
// before any reconnect. A client-side transport error alone shows nothing, since the handler could
// still run after the reconnect. A kind whose sender stalls fails the wait, naming that kind.
func (s *serverChangeSoak) awaitHandled(t *testing.T, dropMark uint64) {
	t.Helper()
	testwait.Until(t, "for each kind, a message made after the stand-in's drop that the senders' listener handled while the gates are closed", func() (string, bool) {
		s.readRequestLines()
		s.mu.Lock()
		defer s.mu.Unlock()
		var waiting []string
		for kind := range kindCount {
			if !s.handledSinceLocked(kind, dropMark) {
				waiting = append(waiting, serverChangeKinds[kind].name)
			}
		}
		return "no message handled yet of the kinds " + strings.Join(waiting, ", "), len(waiting) == 0
	})
}

// handledSinceLocked reports whether the senders' listener has handled a message of kind made
// after mark (handledLocked). The messages are in the order they were made, so it reads them from
// the newest back to the first made after mark. The caller holds mu.
func (s *serverChangeSoak) handledSinceLocked(kind int, mark uint64) bool {
	for _, message := range slices.Backward(s.messages) {
		if message.made <= mark {
			return false
		}
		if message.kind != kind {
			continue
		}
		if _, handled := s.handledLocked(message); handled {
			return true
		}
	}
	return false
}

// drain empties a one-slot signal channel, so a wait reads only an event that comes after it.
func drain[T any](signal chan T) {
	select {
	case <-signal:
	default:
	}
}

// awaitReplicated waits until the notification stream and every KV bucket's stream, the three the
// listener cannot run without among them, are at three replicas with a leader and both other
// replicas current and online (testnats.AwaitStreamCopies).
//
// Each wait ends on those copies, bounded only by the test's deadline: what it waits for is a
// member that was killed or lame-ducked mid-write rejoining and catching its streams up while the
// three senders keep publishing. The thirteen disruptions that passed in the merge-queue run that
// reported this (job 127449806190) came 6.0 s to 9.1 s apart, the 3 s quiet window between them
// included, so this wait over every stream took seconds there; on the fourteenth the notification
// stream was still short of its third settled copy at testnats' 30 s, which no longer ends the wait.
func (s *serverChangeSoak) awaitReplicated(t *testing.T) {
	t.Helper()
	names := []string{bus.Stream}
	for name := range s.js.StreamNames() {
		if strings.HasPrefix(name, "KV_") {
			names = append(names, name)
		}
	}
	for _, bucket := range []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket} {
		if !slices.Contains(names, "KV_"+bucket) {
			t.Fatalf("bucket %s is not listed among the streams %v", bucket, names)
		}
	}
	for _, name := range names {
		testnats.AwaitStreamCopies(t, s.js, name, serverChangeReplicas)
	}
}

// assert logs what each kind did and checks the plan's four assertions, each failure naming the
// kind and the message numbers.
func (s *serverChangeSoak) assert(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	messages := slices.Clone(s.messages)
	frames := slices.Clone(s.frames)
	strays := slices.Clone(s.strays)
	disruptions := slices.Clone(s.disruptions)
	quiet := slices.Clone(s.quiet)
	// handled is where the soak first saw each message handled, the observation the disruptions'
	// gates read, kept as it was made.
	handled := map[*soakMessage]uint64{}
	for _, message := range messages {
		if first, ok := s.handledLocked(message); ok {
			handled[message] = first
		}
	}
	t.Logf("heartbeats H refused %d %v, frame answers that did not go out %d %v",
		len(s.heartbeatFailures), s.heartbeatFailures, len(s.replyFailures), s.replyFailures)
	s.mu.Unlock()
	for _, stray := range strays {
		t.Errorf("the stand-in received a frame of no message the senders sent: %s", stray)
	}

	copies := map[soakID][]soakFrame{}
	for _, frame := range frames {
		copies[frame.id] = append(copies[frame.id], frame)
	}
	// A message's first copy is the one with the earliest place in the soak's order, so no clock
	// decides which copy came first.
	for id := range copies {
		slices.SortFunc(copies[id], func(a, b soakFrame) int { return cmp.Compare(a.order, b.order) })
	}
	// received is the receipt assertions 1 and 4 count: one copy of the message on the stand-in's
	// relay subject, whatever its kind. Every kind reaches the stand-in that way now, so no kind
	// is counted differently.
	received := func(message *soakMessage) bool {
		return len(copies[message.id()]) > 0
	}

	for kind := range kindCount {
		name := serverChangeKinds[kind].name
		var sent, receivedCount, errored, repeats int
		var missing, badRepeats []string
		for _, message := range messages {
			if message.kind != kind {
				continue
			}
			sent++
			if message.failure != "" {
				errored++
			}
			got := copies[message.id()]
			if len(got) > 0 {
				receivedCount++
				repeats += len(got) - 1
			}
			// Assertion 1: no message is missing silently.
			if message.failure == "" && !received(message) {
				missing = append(missing, strconv.Itoa(message.number))
			}
			// Assertion 2: every copy after the first carries the first copy's event_id, or its
			// dedupe_key where that key names the event. A role forward's key keeps the role lane's
			// prefix on every copy, so the two keys compare as they arrived; the minted key pattern
			// admits the prefix.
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
		t.Logf("%s: sent %d, received %d, errored %d, repeats %d", name, sent, receivedCount, errored, repeats)
		if len(missing) > 0 {
			t.Errorf("assertion 1 (no message missing silently): %s messages %s were answered 200 and never received", name, strings.Join(missing, ", "))
		}
		if len(badRepeats) > 0 {
			t.Errorf("assertion 2 (every repeat has its first id): %s messages %s", name, strings.Join(badRepeats, "; "))
		}
	}

	// Assertion 3: the run did what it claims. Each disruption moved the stand-in to another
	// server, and while it was off the hub the senders' listener handled a message of each kind
	// made after its drop: the observation its gate read, an answer or the listener's request
	// line, at a place in the soak's order before the reconnect's.
	kinds := map[string]int{}
	var during [kindCount][]string
	for _, disruption := range disruptions {
		kinds[disruption.kind]++
		outage := disruption.outage
		if outage.server == "" || outage.server == disruption.target {
			t.Errorf("assertion 3 (the run did what it claims): after the %s of %s the stand-in reconnected to %q, not another server", disruption.kind, disruption.target, outage.server)
		}
		for kind := range kindCount {
			var numbers []string
			for _, message := range messages {
				if first, ok := handled[message]; ok && message.kind == kind && message.made > outage.dropMark && first < outage.reconnectMark {
					numbers = append(numbers, strconv.Itoa(message.number))
				}
			}
			if len(numbers) == 0 {
				t.Errorf("assertion 3 (the run did what it claims): after the %s of %s no %s message made after the stand-in's drop was handled by the senders' listener before its reconnect",
					disruption.kind, disruption.target, serverChangeKinds[kind].name)
			}
			during[kind] = append(during[kind], numbers...)
		}
	}
	for _, kind := range []string{"lame duck", "kill"} {
		if kinds[kind] < serverChangeDisruptionsOfEachKind {
			t.Errorf("assertion 3 (the run did what it claims): %d disruptions by %s, want at least %d", kinds[kind], kind, serverChangeDisruptionsOfEachKind)
		}
	}
	for kind := range kindCount {
		t.Logf("%s messages made after a drop and handled before its reconnect: %s", serverChangeKinds[kind].name, strings.Join(during[kind], ", "))
	}

	// Assertion 4: liveness when nothing moves.
	for kind := range kindCount {
		var dead []string
		for _, phase := range quiet {
			for _, message := range phase {
				if message.kind != kind {
					continue
				}
				switch {
				case message.failure != "":
					dead = append(dead, fmt.Sprintf("%d (%s)", message.number, message.failure))
				case !received(message):
					dead = append(dead, fmt.Sprintf("%d (answered 200, never received)", message.number))
				}
			}
		}
		if len(dead) > 0 {
			t.Errorf("assertion 4 (liveness): %s messages of a quiet phase were not answered 200 and received: %s", serverChangeKinds[kind].name, strings.Join(dead, "; "))
		}
	}
}

// lastLines is the last n lines of text, for a failure log that a whole run's output would bury.
func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
