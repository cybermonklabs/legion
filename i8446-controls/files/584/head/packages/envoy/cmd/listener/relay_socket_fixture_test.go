package main

// relay_socket_fixture_test.go is the relay socket's test plumbing, shared by its in-process rows
// (relay_socket_test.go, relay_socket_reconnect_test.go) and its live rows
// (relay_socket_live_test.go): the in-process rig of two edge replicas, the session's socket
// client and the frames it decodes, and the helpers that publish a relay frame and read what a
// replica holds.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The edge project every row of this file's rig admits, and the second project a row names when
// it changes what a token lists.
const (
	relaySocketProject      = "PRIV"
	relaySocketOtherProject = "INFRA"
	relaySocketPerson       = "outside@example.com"
	// relaySocketTestCheck is how often a socket of this file's rig asks the broker again: a
	// tenth of a second, so a row that waits for a close waits for it within a second of the
	// answer that ends it.
	relaySocketTestCheck = 100 * time.Millisecond
)

// relaySocketClock is the rig's reading of now for the verifier's cache and for the socket's own
// test of whether a token's expiry has passed, so a row moves past the five seconds a live answer
// is reused for (ciphertoken.AffirmativeCacheTTL) without sleeping through them. A proof's own
// window is the library's, on the real clock, which is why this clock starts at the real one and
// only moves forward.
type relaySocketClock struct {
	mu     sync.Mutex
	offset time.Duration
}

func (c *relaySocketClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset)
}

func (c *relaySocketClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

// relaySocketRig is two replicas of an edge deployment over the in-process server. The owner is
// the replica that holds the session's consumer and relays it, as an edge listener's relay runs:
// its receipts arrive under bus.RelayReplyPrefix. The socket is the other replica's: its /v1
// behind apiAuth with broker tokens on, on a NATS connection of its own, the broker the stub that
// answers what each row says each token is.
type relaySocketRig struct {
	owner   *relayRig
	client  *bus.Client
	sockets *relaySockets
	server  *httptest.Server
	broker  *ciphertokentest.StubBroker
	caller  *ciphertokentest.Caller
	clock   *relaySocketClock
	logs    *cmdtest.LockedBuffer
	// proxy is the socket replica's way to the server when a row asked for one
	// (withSocketNATSLatency, withSocketNATSProxy), nil otherwise: a row cuts it to make that
	// replica's connection reconnect.
	proxy *testnats.Proxy
}

// relaySocketRigOption changes how newRelaySocketRig builds the socket's replica.
type relaySocketRigOption func(*relaySocketRigConfig)

type relaySocketRigConfig struct {
	// natsLatency is the round trip the socket replica's own connection is given once it has
	// connected (testnats.Proxy.SetLatency), so a row can tell a subscribe that reached the server
	// from one that has not yet; none by default.
	natsLatency time.Duration
	// proxied puts the socket replica's connection behind a proxy with no added latency
	// (withSocketNATSProxy), which a row can cut.
	proxied bool
	// checkEvery is the sockets' check interval, relaySocketTestCheck by default.
	checkEvery time.Duration
	// maxSockets is the replica's socket cap, relaySocketMaxPerListener by default.
	maxSockets int
	// pendingMsgs and pendingBytes are what one socket may hold for its client, the replica's
	// own by default.
	pendingMsgs, pendingBytes int
	// budget is what the replica's sockets together may hold, relaySocketReplicaPendingBytes by
	// default, and callerBudget what one caller's may, relaySocketCallerPendingBytes by default.
	budget, callerBudget int64
	// closeGrace is how long a closed socket waits for its close frame to be written,
	// relaySocketCloseGrace by default.
	closeGrace time.Duration
	// writeWait bounds one data frame's write and one ping's, relaySocketWriteWait by default.
	writeWait time.Duration
	// flushWait bounds the flush that makes the server hold a sub, an unsub or a pub,
	// relaySocketFlushWait by default.
	flushWait time.Duration
	// held, when set, is the gate every connection the replica's server accepts writes through
	// (heldWrites), which a row holds to hold a socket's writer inside a write.
	held *heldWrites
	// socketClock, when set, is the clock the sockets' check ticker runs on (withSocketClock),
	// clock.Real() otherwise.
	socketClock *clocktest.Fake
	// controlWrites, when set, records the closes relaySocket.end writes and the pings
	// relaySocket.ping writes through relaySockets.writeControl (withControlWrites).
	controlWrites *controlWrites
	// checkContext, when set, gives each check's ask of the broker its context (withCheckContext),
	// relaySocketCheckWait from now otherwise.
	checkContext func() (context.Context, context.CancelFunc)
	// upgradeWait is the upgrader's HandshakeTimeout (withUpgradeWait), relaySocketWriteWait by
	// default.
	upgradeWait time.Duration
	// brokerHTTP, when set, is the client the broker-token verifier asks the broker on
	// (withBrokerHTTP); otherwise the verifier's own, which the rig's WaitArm bounds at the test's
	// give-up.
	brokerHTTP *http.Client
	// connectOptions are options on the socket replica's own NATS connection, such as the max
	// payload a notice row holds it to (bus.WithMaxPayloadCap); none by default.
	connectOptions []bus.ConnectOption
}

func withSocketNATSLatency(rtt time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.natsLatency = rtt }
}

func withSocketNATSProxy() relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.proxied = true }
}

func withCheckEvery(every time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.checkEvery = every }
}

func withMaxSockets(n int) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.maxSockets = n }
}

func withPendingLimits(msgs, bytes int) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.pendingMsgs, c.pendingBytes = msgs, bytes }
}

func withReplicaBudget(bytes int64) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.budget = bytes }
}

func withCallerBudget(bytes int64) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.callerBudget = bytes }
}

// withCloseGrace changes how long a closed socket waits for its close frame to be written
// (relaySockets.closeGrace, relaySocketCloseGrace by default), so a row can test the close deadline
// or read the order of a close and a data frame on the wire with no deadline deciding it.
func withCloseGrace(grace time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.closeGrace = grace }
}

// withWriteWait raises how long one data frame's write and one ping's may take
// (relaySockets.writeWait, relaySocketWriteWait by default), so a row that holds its client's
// reads decides nothing by that deadline.
func withWriteWait(wait time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.writeWait = wait }
}

// withFlushWait raises how long the flush of a sub, an unsub or a pub may take
// (relaySockets.flushWait, relaySocketFlushWait by default), so a row whose server answers late
// fails at its own give-up rather than at that bound.
func withFlushWait(wait time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.flushWait = wait }
}

// withHeldWrites has every connection the socket's replica accepts write through held's gate, so a
// row holds a socket's writer inside a write for as long as the row takes, or, under
// heldWrites.deadlines, until the write's own deadline (heldWrites).
func withHeldWrites(held *heldWrites) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.held = held }
}

// withSocketClock runs the sockets' check ticker on fake (relaySockets.clock, clock.Real() by
// default), so a row makes each check by moving fake once it sees the check armed. Every network
// deadline, the token's expiry timer and the rig's own clock stay where they are.
func withSocketClock(fake *clocktest.Fake) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.socketClock = fake }
}

// withControlWrites records the closes relaySocket.end writes and the pings relaySocket.ping
// writes through rec (relaySockets.writeControl, gorilla/websocket's WriteControl by default).
// A row reads each call as it is made, and its error once gorilla returns it.
func withControlWrites(rec *controlWrites) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.controlWrites = rec }
}

// withCheckContext has each check's ask of the broker take the context f gives
// (relaySockets.checkContext, relaySocketCheckWait from now by default), so a row bounds that ask
// by its own give-up rather than by a span of the product's.
func withCheckContext(f func() (context.Context, context.CancelFunc)) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.checkContext = f }
}

// withUpgradeWait raises the upgrader's HandshakeTimeout (relaySocketWriteWait by default), the
// write deadline of the upgrade's answer, so a row decides nothing by it.
func withUpgradeWait(wait time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.upgradeWait = wait }
}

// withBrokerHTTP replaces the broker-token verifier's HTTP client, including its request and
// transport timeouts. A client and transport with no timeout leave each ask bounded by its
// context: the upgrade request's, or the check's (withCheckContext).
func withBrokerHTTP(client *http.Client) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.brokerHTTP = client }
}

func newRelaySocketRig(t *testing.T, options ...relaySocketRigOption) *relaySocketRig {
	t.Helper()
	config := relaySocketRigConfig{checkEvery: relaySocketTestCheck}
	for _, option := range options {
		option(&config)
	}
	grant, err := newEdgeGrant("edge-a", []string{relaySocketProject}, metrics.New())
	if err != nil {
		t.Fatalf("the owner's edge grant: %v", err)
	}
	owner := newRelayRigUnownedAs(t, relayPauseFirst, relayPauseMax, grant)
	owner.relays.setOwned(true)

	url := owner.url
	var proxy *testnats.Proxy
	if config.natsLatency > 0 || config.proxied {
		proxy = testnats.StartProxy(t, url)
		url = proxy.URL()
	}
	rig := newRelaySocketReplica(t, url, config)
	// The replica connects (newRelaySocketReplica) before its link slows: through the latency, its
	// CONNECT would reach nats-server a round trip after the server sent its INFO, against the
	// server's auth timeout (Proxy.SetLatency).
	if config.natsLatency > 0 {
		proxy.SetLatency(config.natsLatency)
	}
	rig.owner, rig.proxy = owner, proxy
	return rig
}

// newRelaySocketReplica is the socket's replica of an edge deployment alone, over the server url
// names, built as config says: its /v1 behind apiAuth with broker tokens on, on a NATS connection
// of its own, the broker the stub that answers what each row says each token is. The rig it
// answers holds no owner: whatever publishes on a session's relay subject on that server is what
// the session's socket is offered.
func newRelaySocketReplica(t *testing.T, url string, config relaySocketRigConfig) *relaySocketRig {
	t.Helper()
	client, err := bus.Connect([]string{url}, config.connectOptions...)
	if err != nil {
		t.Fatalf("connect the socket's replica: %v", err)
	}
	t.Cleanup(client.Close)

	broker := ciphertokentest.NewStubBroker(t)
	clock := &relaySocketClock{}
	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL:        broker.Server.URL,
		AccountTokenFile: "/var/run/secrets/broker/token",
		Origin:           listenerBrokerOrigin,
	})
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.Server.URL,
		Account:   listenerBrokerAccount("listener-account-token"),
		Origins:   []string{listenerBrokerOrigin},
		Replay:    &spentProofsInMemory{},
		Address:   listenerSourceAddress,
		Now:       clock.now,
		HTTP:      config.brokerHTTP,
		// The socket's tests read what the broker answers, not its five-second bound.
		WaitArm: testwait.BoundArm(t),
	})
	if err != nil {
		t.Fatalf("build the broker-token verifier: %v", err)
	}
	tokens.verifier.Store(verifier)

	logs := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the socket replica's log:\n%s", logs.String())
		}
	})
	logger := logging.NewWithWriter("edge-b", logs)
	sockets := newRelaySockets(client, tokens, logger)
	sockets.relaySocketCheckEvery = config.checkEvery
	if config.maxSockets > 0 {
		sockets.maxSockets = config.maxSockets
	}
	if config.pendingMsgs > 0 {
		sockets.pendingMsgs, sockets.pendingBytes = config.pendingMsgs, config.pendingBytes
	}
	if config.budget > 0 {
		sockets.budget = config.budget
	}
	if config.callerBudget > 0 {
		sockets.callerBudget = config.callerBudget
	}
	if config.closeGrace > 0 {
		sockets.closeGrace = config.closeGrace
	}
	if config.writeWait > 0 {
		sockets.writeWait = config.writeWait
	}
	if config.flushWait > 0 {
		sockets.flushWait = config.flushWait
	}
	if config.socketClock != nil {
		sockets.clock = config.socketClock
	}
	if config.controlWrites != nil {
		sockets.writeControl = config.controlWrites.write
	}
	if config.checkContext != nil {
		sockets.checkContext = config.checkContext
	}
	if config.upgradeWait > 0 {
		sockets.upgrader.HandshakeTimeout = config.upgradeWait
	}
	sockets.now = clock.now
	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{client: client, relaySockets: sockets}, "edge-b", logger)
	server := httptest.NewUnstartedServer(apiAuth(listenerAPIAuth{brokers: tokens, logger: logger}, routes))
	if config.held != nil {
		server.Listener = config.held.listen(server.Listener)
	}
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(sockets.stop)
	return &relaySocketRig{
		client: client, sockets: sockets, server: server,
		broker: broker, caller: ciphertokentest.NewCaller(t), clock: clock, logs: logs,
	}
}

// relaySocketAnswer is the broker's answer about a token traded for session acting for the rig's
// person, listing projects and expiring after life: what an outside agent's access token is.
func relaySocketAnswer(session, jkt string, life time.Duration, projects ...string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      session,
		Person:       relaySocketPerson,
		ProjectScope: ciphertoken.ProjectScopePerson,
		Projects:     projects,
		ExpiresAt:    time.Now().Add(life).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

// relaySocketPath is session's relay socket.
func relaySocketPath(session string) string { return "/v1/sessions/" + session + "/relay" }

// upgradeHeader is the upgrade's credential: token under the DPoP scheme and a proof the rig's
// caller signed for a GET of session's socket at the listener's own origin.
func (rig *relaySocketRig) upgradeHeader(t *testing.T, session, token string) http.Header {
	t.Helper()
	signed := rig.caller.Signed(t, http.MethodGet, listenerBrokerOrigin+relaySocketPath(session), token)
	return http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
}

// dialAs opens session's relay socket presenting header, offering the subprotocols named, and
// answers the socket (nil when the upgrade was refused) with the upgrade's response.
func (rig *relaySocketRig) dialAs(t *testing.T, session string, header http.Header, subprotocols ...string) (*relaySocketClient, *http.Response, error) {
	t.Helper()
	dialer := websocket.Dialer{Subprotocols: subprotocols, HandshakeTimeout: testwait.UntilGiveUp(t)}
	conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(rig.server.URL, "http")+relaySocketPath(session), header)
	if err != nil {
		return nil, response, err
	}
	return startRelaySocketClient(t, conn), response, nil
}

// open is a socket session opened with a fresh token the broker holds live for an hour, listing
// the rig's project, which it fails the test unless the upgrade admits.
func (rig *relaySocketRig) open(t *testing.T, session string) (*relaySocketClient, string) {
	t.Helper()
	return rig.openAs(t, relaySocketPerson, session)
}

// openAs is open for a session of person.
func (rig *relaySocketRig) openAs(t *testing.T, person, session string) (*relaySocketClient, string) {
	t.Helper()
	token := "access-token-of-" + session + "-" + t.Name()
	answer := relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject)
	answer.Person = person
	rig.broker.Says(token, answer)
	return rig.openWith(t, session, token), token
}

// openWith opens session's socket with token, failing the test unless the upgrade admits it.
func (rig *relaySocketRig) openWith(t *testing.T, session, token string) *relaySocketClient {
	t.Helper()
	client, response, err := rig.dialAs(t, session, rig.upgradeHeader(t, session, token), relaySubprotocol)
	if err != nil {
		t.Fatalf("open the relay socket of %s: %v (%s)\n%s", session, err, describeUpgrade(response), rig.logs.String())
	}
	if got := client.conn.Subprotocol(); got != relaySubprotocol {
		t.Fatalf("the socket was opened with the subprotocol %q, want %q", got, relaySubprotocol)
	}
	return client
}

// revoke has the broker hold token live no longer, as a revoke does, and moves the rig's clock past
// the time its last live answer is reused for (ciphertoken.AffirmativeCacheTTL).
func (rig *relaySocketRig) revoke(token string) {
	rig.broker.Says(token, ciphertoken.Introspection{})
	// F-584: the broker's first answer after the revoke comes 1.5 s late.
	var late sync.Once
	rig.broker.Answers(token, func(w http.ResponseWriter) {
		late.Do(func() {
			time.Sleep(1500 * time.Millisecond)
			fmt.Println("FORCED 584")
		})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ciphertoken.Introspection{})
	})
	rig.clock.advance(ciphertoken.AffirmativeCacheTTL + time.Second)
}

// describeUpgrade is an upgrade's refusal as a failure names it: its status and its body.
func describeUpgrade(response *http.Response) string {
	if response == nil {
		return "no response"
	}
	body := &bytes.Buffer{}
	if response.Body != nil {
		_, _ = body.ReadFrom(response.Body)
	}
	return response.Status + " " + strings.TrimSpace(body.String())
}

// relayFrameRead is one frame the server sent a socket client, decoded as the wire spells it
// (relay_socket.go).
type relayFrameRead struct {
	Op      string              `json:"op"`
	SID     *int64              `json:"sid"`
	Subject string              `json:"subject"`
	Reply   string              `json:"reply"`
	Headers map[string][]string `json:"headers"`
	Data    string              `json:"data"`
	Code    string              `json:"code"`
	// raw is the frame's own text, so a row can read a field's presence and not only its value.
	raw string
}

// relaySocketClient is a session's end of a relay socket: one goroutine reads every frame the
// server sends, answering the server's pings as gorilla's client does, and hands each frame, each
// pong and the close the server ends with to the row.
type relaySocketClient struct {
	t      *testing.T
	conn   *websocket.Conn
	frames chan relayFrameRead
	pongs  chan time.Time
	// closed carries the close the read ended with: the server's close frame, or the error that
	// ended the read without one.
	closed  chan error
	writeMu sync.Mutex
	// giveUp ends at the test's give-up, where the rig's asks of the broker end too: a close read
	// past it can be the 1013 broker_unavailable that caused, and a failure on it names the give-up.
	giveUp context.Context
}

func startRelaySocketClient(t *testing.T, conn *websocket.Conn) *relaySocketClient {
	t.Helper()
	client := &relaySocketClient{t: t, conn: conn, frames: make(chan relayFrameRead, 64), pongs: make(chan time.Time, 8), closed: make(chan error, 1), giveUp: testwait.Context(t)}
	stopping := make(chan struct{})
	stopped := make(chan struct{})
	conn.SetPongHandler(func(string) error {
		select {
		case client.pongs <- time.Now():
			return nil
		case <-stopping:
			return net.ErrClosed
		}
	})
	t.Cleanup(func() {
		close(stopping)
		_ = conn.Close()
		joinWorker(t, "the relay socket client's reader to stop", stopped)
	})
	go func() {
		defer close(stopped)
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				select {
				case client.closed <- err:
				case <-stopping:
				}
				return
			}
			frame := relayFrameRead{raw: string(data)}
			if err := json.Unmarshal(data, &frame); err != nil {
				select {
				case client.closed <- err:
				case <-stopping:
				}
				return
			}
			select {
			case client.frames <- frame:
			case <-stopping:
				return
			}
		}
	}()
	return client
}

// send writes one client frame.
func (c *relaySocketClient) send(frame map[string]any) {
	c.t.Helper()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.conn.WriteJSON(frame); err != nil {
		c.t.Fatalf("send %v: %v", frame, err)
	}
}

// sendRaw writes one WebSocket message of kind holding data as it is, which may be no frame the
// wire reads.
func (c *relaySocketClient) sendRaw(kind int, data []byte) {
	c.t.Helper()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.conn.WriteMessage(kind, data); err != nil {
		c.t.Fatalf("send %s: %v", data, err)
	}
}

func (c *relaySocketClient) sub(sid int, subject string) {
	c.t.Helper()
	c.send(map[string]any{"op": "sub", "sid": sid, "subject": subject})
}

// subscribed subscribes subject as sid and returns once a ping sent after the sub has its pong:
// once the replica holds the subscription. The wait for the pong is the shared one
// (testwait.Receive), bounded only by the test's give-up.
func (c *relaySocketClient) subscribed(sid int, subject string) {
	c.t.Helper()
	c.sub(sid, subject)
	c.ping()
	testwait.Receive(c.t, "the pong to the ping sent after sub "+strconv.Itoa(sid)+" of "+subject, c.pongs)
}

// subscribeOwn subscribes session's own relay subject as sid 1, as the client does, and returns
// once a ping sent after the sub has its pong: once the replica holds the subscription
// (subscribed).
func (c *relaySocketClient) subscribeOwn(session string) {
	c.t.Helper()
	c.subscribed(1, bus.DeliverSubject(session))
}

func (c *relaySocketClient) pub(subject, data string) {
	c.t.Helper()
	c.send(map[string]any{"op": "pub", "subject": subject, "data": base64.StdEncoding.EncodeToString([]byte(data))})
}

// ping sends a ping, as the client's flush() does.
func (c *relaySocketClient) ping() {
	c.t.Helper()
	if err := c.pingInWait(); err != nil {
		c.t.Fatalf("send a ping: %v", err)
	}
}

// pingInWait is ping for a wait's ping, whose write is bounded by the test's give-up: a ping that
// fails from that moment on answers its error, for the wait to report its give-up. An earlier
// failure fails the test at once, as ping's does.
func (c *relaySocketClient) pingInWait() error {
	c.t.Helper()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(testwait.UntilGiveUp(c.t))); err != nil {
		if testwait.UntilGiveUp(c.t) <= 0 {
			return err
		}
		c.t.Fatalf("send a ping: %v", err)
	}
	return nil
}

// next is the next frame within the bound, failing the test when none arrives. A frame the reader
// queued before the close came first on the wire, and is the next frame: the reader puts each frame
// on frames before it reads on, so once the close is on closed, every frame before it is already on
// frames. A select over both would pick either at random when both are ready - under load, where
// the reader queues the server's last frame and its close before the row asks - and report a frame
// that did arrive as missing; so next takes a queued frame first, and on the close looks at frames
// once more before it fails, putting the close back for closeCode.
func (c *relaySocketClient) next(within time.Duration) relayFrameRead {
	c.t.Helper()
	select {
	case frame := <-c.frames:
		return frame
	default:
	}
	select {
	case frame := <-c.frames:
		return frame
	case err := <-c.closed:
		select {
		case frame := <-c.frames:
			c.closed <- err
			return frame
		default:
		}
		if testwait.PastGiveUp(c.giveUp) {
			c.t.Fatalf("the next frame: gave up at the test's give-up; the socket closed past it: %v", err)
		}
		c.t.Fatalf("the socket closed (%v) before a frame arrived", err)
	case <-time.After(within):
		c.t.Fatalf("no frame arrived within %s", within)
	}
	return relayFrameRead{}
}

// closeQueued waits for the reader to have read the server's close, after every frame before it:
// the state in which next must still answer the frames first. A row calls it to stand where load
// puts it. It sets no span of its own: a close that load holds back is still a close, so the wait
// ends when the close is queued or gives up 30 s before the test binary's deadline (testwait.Until).
func (c *relaySocketClient) closeQueued() {
	c.t.Helper()
	testwait.Until(c.t, "the reader to read the server's close", func() (int, bool) {
		queued := len(c.closed)
		return queued, queued == 1
	})
}

// none fails the test when a frame arrives within the window.
func (c *relaySocketClient) none(window time.Duration, what string) {
	c.t.Helper()
	select {
	case frame := <-c.frames:
		c.t.Fatalf("%s: the socket sent %s within %s, want nothing", what, frame.raw, window)
	case <-time.After(window):
	}
}

// closeCode waits up to within for the server to close the socket and answers its close frame's
// code and text, failing the test when the socket stays open or ends without a close frame.
func (c *relaySocketClient) closeCode(within time.Duration) (int, string) {
	c.t.Helper()
	select {
	case err := <-c.closed:
		var closed *websocket.CloseError
		if !errors.As(err, &closed) {
			if testwait.PastGiveUp(c.giveUp) {
				c.t.Fatalf("the socket's close frame: gave up at the test's give-up; the socket closed past it: %v", err)
			}
			c.t.Fatalf("the socket ended with %v, not a close frame", err)
		}
		return closed.Code, closed.Text
	case frame := <-c.frames:
		c.t.Fatalf("the socket sent %s, want it closed", frame.raw)
	case <-time.After(within):
		c.t.Fatalf("the socket was still open %s later", within)
	}
	return 0, ""
}

// stillOpen fails the test when the socket closes within the window.
func (c *relaySocketClient) stillOpen(window time.Duration, what string) {
	c.t.Helper()
	select {
	case err := <-c.closed:
		if testwait.PastGiveUp(c.giveUp) {
			c.t.Fatalf("%s: gave up at the test's give-up; the socket closed past it: %v", what, err)
		}
		c.t.Fatalf("%s: the socket closed within %s (%v), want it open", what, window, err)
	case <-time.After(window):
	}
}

// sid is a frame's sid, failing the test when it names none.
func (f relayFrameRead) sid(t *testing.T) int64 {
	t.Helper()
	if f.SID == nil {
		t.Fatalf("the frame %s names no sid", f.raw)
	}
	return *f.SID
}

// data is a msg frame's data, decoded.
func (f relayFrameRead) data(t *testing.T) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(f.Data)
	if err != nil {
		t.Fatalf("the frame %s carries data that is not base64: %v", f.raw, err)
	}
	return data
}

// openSocket is the socket the rig's replica holds open for session once its upgrade is attached,
// waited for until the test's give-up.
func (rig *relaySocketRig) openSocket(t *testing.T, session string) *relaySocket {
	t.Helper()
	return testwait.Until(t, "the replica to hold an open socket of "+session, func() (*relaySocket, bool) {
		rig.sockets.mu.Lock()
		defer rig.sockets.mu.Unlock()
		for socket := range rig.sockets.open[session] {
			if socket.conn != nil {
				return socket, true
			}
		}
		return nil, false
	})
}

// awaitSubscription is the subscription the socket holds once its client's sub is taken, waited
// for until the test's give-up.
func (socket *relaySocket) awaitSubscription(t *testing.T) *natsgo.Subscription {
	t.Helper()
	return testwait.Until(t, "the socket of "+socket.session+" to take a subscription", func() (*natsgo.Subscription, bool) {
		socket.subsMu.Lock()
		defer socket.subsMu.Unlock()
		for _, sub := range socket.subs {
			return sub, true
		}
		return nil, false
	})
}

// holds is how many sockets of session the rig's replica holds open.
func (rig *relaySocketRig) holds(session string) int {
	rig.sockets.mu.Lock()
	defer rig.sockets.mu.Unlock()
	return len(rig.sockets.open[session])
}

// callerRecords is how many callers the rig's replica keeps a record of (relaySockets.callers).
func (rig *relaySocketRig) callerRecords() int {
	rig.sockets.mu.Lock()
	defer rig.sockets.mu.Unlock()
	return len(rig.sockets.callers)
}

// relayFrameReceipt is a receipt subject of a relay frame of session, shaped as an edge relay
// names one (relayReceiptOf): the receipt family, a machine id, a relay's nuid, the session and a
// token of its own.
func relayFrameReceipt(session string) string {
	return bus.SessionReplySubject(bus.RelayReplyPrefix+"edge-rows.rows", session)
}

// publishRelayFrame publishes, on session's relay subject, a message shaped as a relay frame -
// its receipt subject a receipt of session's (relayFrameReceipt) - carrying header and the relay's
// Envoy-Subject, set on header itself. The subject and the envelope are an event of
// relaySocketProject, which the edge's rule (edgeFrameVerdict) passes to a socket of any session
// whose token lists it, so a row that holds a frame away from a socket holds it there by the
// socket's subscriptions alone.
func publishRelayFrame(t *testing.T, url, session string, header natsgo.Header) *natsgo.Msg {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	if header == nil {
		header = natsgo.Header{}
	}
	subject := "notifications.dispatch.issue." + relaySocketProject + "." + relaySocketProject + "-1.comment.created"
	header.Set(bus.RelayHeaderSubject, subject)
	msg := &natsgo.Msg{
		Subject: bus.DeliverSubject(session),
		Reply:   relayFrameReceipt(session),
		Header:  header,
		Data:    marshalListenerEnvelope(t, listenerTestEnvelope(subject, "row-"+t.Name())),
	}
	if err := conn.PublishMsg(msg); err != nil {
		t.Fatalf("publish a frame for %s: %v", session, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the frame for %s: %v", session, err)
	}
	return msg
}

// dialStalled opens session's socket with token on a client that reads nothing, subscribes the
// session's relay subject as sid 1, and answers the client's connection and the replica's socket
// once the replica holds its subscription.
func (rig *relaySocketRig) dialStalled(t *testing.T, session, token string) (*websocket.Conn, *relaySocket) {
	t.Helper()
	return rig.dialSubscribed(t, session, token, &websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: testwait.UntilGiveUp(t)})
}

// dialSubscribed opens session's socket with token through dialer, which the row reads itself,
// subscribes the session's relay subject as sid 1, and answers the client's connection and the
// replica's socket once the replica holds its subscription.
func (rig *relaySocketRig) dialSubscribed(t *testing.T, session, token string, dialer *websocket.Dialer) (*websocket.Conn, *relaySocket) {
	t.Helper()
	conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(rig.server.URL, "http")+relaySocketPath(session), rig.upgradeHeader(t, session, token))
	if err != nil {
		t.Fatalf("open the socket of %s: %v (%s)", session, err, describeUpgrade(response))
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.WriteJSON(map[string]any{"op": "sub", "sid": 1, "subject": bus.DeliverSubject(session)}); err != nil {
		t.Fatalf("send the sub: %v", err)
	}
	socket := rig.openSocket(t, session)
	socket.awaitSubscription(t)
	return conn, socket
}

// dialCounted opens session's socket with token on a client that counts what it reads
// (countingDialer), subscribes the session's relay subject as sid 1 (dialSubscribed), and answers
// the client's connection, its countedConn and the replica's socket once the replica holds its
// subscription.
func (rig *relaySocketRig) dialCounted(t *testing.T, session, token string) (*websocket.Conn, *countedConn, *relaySocket) {
	t.Helper()
	dialer, counted := countingDialer(testwait.UntilGiveUp(t))
	conn, socket := rig.dialSubscribed(t, session, token, dialer)
	return conn, counted(), socket
}

// flood publishes n relay frames of 512 KiB on session's relay subject, far more than a
// connection's buffers hold when n is in the tens, and returns once the server holds them, a flush
// bounded only by the test's give-up (testnats.Context, which gives a deadline nats.go's flush
// accepts under -timeout 0 too), not nats.go's 10 s (Conn.Flush), which a loaded server can
// outlast while it takes one flood of 10 MiB beside the others. Each names an event of
// relaySocketProject as its stored subject, so each is eligible for forwarding (edgeFrameVerdict).
// Queue and budget limits can still drop frames.
func flood(t *testing.T, url, session string, n int) {
	t.Helper()
	if err := publishFlood(t, url, session, n).FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the frames: %v", err)
	}
}

// publishFlood publishes flood's n frames on a connection of its own and returns it without waiting
// for an explicit flush. The caller chooses the flush context.
func publishFlood(t *testing.T, url, session string, n int) *natsgo.Conn {
	t.Helper()
	publisher := testnats.Connect(t, url)
	t.Cleanup(publisher.Close)
	data := bytes.Repeat([]byte("x"), 512<<10)
	header := natsgo.Header{bus.RelayHeaderSubject: {"notifications.dispatch.issue." + relaySocketProject + "." + relaySocketProject + "-1.comment.created"}}
	for i := range n {
		if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: header, Data: data}); err != nil {
			t.Fatalf("publish frame %d: %v", i, err)
		}
	}
	return publisher
}
