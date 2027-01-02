package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	relaySocketProject      = "PRIV"
	relaySocketOtherProject = "INFRA"
	relaySocketPerson       = "outside@example.com"
	relaySocketTestCheck    = 100 * time.Millisecond
)

type relaySocketClock struct {
	mu        sync.Mutex
	offset    time.Duration
	stoppedAt time.Time
}

func (c *relaySocketClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.stoppedAt
	if now.IsZero() {
		now = time.Now()
	}
	return now.Add(c.offset)
}

func (c *relaySocketClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

type relaySocketRig struct {
	owner   *relayRig
	client  *bus.Client
	sockets *relaySockets
	server  *httptest.Server
	broker  *ciphertokentest.StubBroker
	caller  *ciphertokentest.Caller
	clock   *relaySocketClock
	logs    *cmdtest.LockedBuffer
	proxy   *testnats.Proxy
}

type relaySocketRigOption func(*relaySocketRigConfig)

type relaySocketRigConfig struct {
	natsLatency               time.Duration
	proxied                   bool
	checkEvery                time.Duration
	maxSockets                int
	pendingMsgs, pendingBytes int
	budget, callerBudget      int64
	closeGrace                time.Duration
	writeWait                 time.Duration
	flushWait                 time.Duration
	ownerReceiptWait          time.Duration
	ownerAckWait              time.Duration
	held                      *heldWrites
	socketClock               *clocktest.Fake
	verifierTime              time.Time
	controlWrites             *controlWrites
	checkContext              func() (context.Context, context.CancelFunc)
	upgradeWait               time.Duration
	brokerHTTP                *http.Client
	movedAfterAdmission       time.Duration
	newExpiryTimer            func(time.Duration) clock.Timer
	connectOptions            []bus.ConnectOption
	account                   ciphertoken.Account
	ownerOptions              []bus.ConnectOption
	ownerClock                clock.Clock
}

func withSocketNATSLatency(rtt time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.natsLatency = rtt }
}

func withSocketNATSProxy() relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.proxied = true }
}

func withOwnerClient(options ...bus.ConnectOption) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.ownerOptions = options }
}

func withOwnerClock(c clock.Clock) relaySocketRigOption {
	return func(config *relaySocketRigConfig) { config.ownerClock = c }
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

func withCloseGrace(grace time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.closeGrace = grace }
}

func withWriteWait(wait time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.writeWait = wait }
}

func withFlushWait(wait time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.flushWait = wait }
}

func withOwnerReceiptWait(wait time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.ownerReceiptWait = wait }
}

func withOwnerAckWait(wait time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.ownerAckWait = wait }
}

func withHeldWrites(held *heldWrites) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.held = held }
}

func withSocketClock(fake *clocktest.Fake) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.socketClock = fake }
}

func withStoppedVerifierClock(at time.Time) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.verifierTime = at }
}

func withControlWrites(rec *controlWrites) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.controlWrites = rec }
}

func withCheckContext(f func() (context.Context, context.CancelFunc)) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.checkContext = f }
}

func withUpgradeWait(wait time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.upgradeWait = wait }
}

func withBrokerHTTP(client *http.Client) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.brokerHTTP = client }
}

func withClockMovedAfterAdmission(d time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.movedAfterAdmission = d }
}

func withExpiryTimer(newTimer func(time.Duration) clock.Timer) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.newExpiryTimer = newTimer }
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
	owner := newRelayRigUnownedAsWith(t, relayPauseFirst, relayPauseMax, grant, config.ownerOptions...)
	owner.relays.clock = config.ownerClock
	if config.ownerReceiptWait > 0 {
		owner.relays.receiptWait = config.ownerReceiptWait
	}
	if config.ownerAckWait > 0 {
		owner.relays.delivery.consumers.SetAckWait(config.ownerAckWait)
	}
	owner.relays.setOwned(endlessTerm())

	url := owner.url
	var proxy *testnats.Proxy
	if config.natsLatency > 0 || config.proxied {
		proxy = testnats.StartProxy(t, url)
		url = proxy.URL()
	}
	rig := newRelaySocketReplica(t, url, config)
	if config.natsLatency > 0 {
		proxy.SetLatency(config.natsLatency)
	}
	rig.owner, rig.proxy = owner, proxy
	return rig
}

func newRelaySocketReplica(t *testing.T, url string, config relaySocketRigConfig) *relaySocketRig {
	t.Helper()
	client, err := bus.Connect([]string{url}, config.connectOptions...)
	if err != nil {
		t.Fatalf("connect the socket's replica: %v", err)
	}
	t.Cleanup(client.Close)

	broker := ciphertokentest.NewStubBroker(t)
	clock := &relaySocketClock{stoppedAt: config.verifierTime}
	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL:        broker.Server.URL,
		AccountTokenFile: "/var/run/secrets/broker/token",
		Origin:           listenerBrokerOrigin,
	})
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.Server.URL,
		Account:   cmp.Or[ciphertoken.Account](config.account, listenerBrokerAccount("listener-account-token")),
		Origins:   []string{listenerBrokerOrigin},
		Replay:    &spentProofsInMemory{},
		Address:   listenerSourceAddress,
		Now:       clock.now,
		HTTP:      config.brokerHTTP,
		WaitArm:   testwait.BoundArm(t),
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
	if config.newExpiryTimer != nil {
		sockets.newExpiryTimer = config.newExpiryTimer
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
	var admitted http.Handler = routes
	if config.movedAfterAdmission > 0 {
		admitted = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			clock.advance(config.movedAfterAdmission)
			routes.ServeHTTP(w, r)
		})
	}
	server := httptest.NewUnstartedServer(apiAuth(listenerAPIAuth{brokers: tokens, logger: logger}, admitted))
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

func relaySocketAnswer(session, jkt string, life time.Duration, projects ...string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      session,
		Person:       relaySocketPerson,
		ProjectScope: ciphertoken.ProjectScopePerson,
		Projects:     projects,
		ExpiresAt:    time.Now().Add(life).Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func relaySocketPath(session string) string { return "/v1/sessions/" + session + "/relay" }

func (rig *relaySocketRig) upgradeHeader(t *testing.T, session, token string) http.Header {
	t.Helper()
	signed := rig.caller.Signed(t, http.MethodGet, listenerBrokerOrigin+relaySocketPath(session), token)
	return http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
}

func (rig *relaySocketRig) dialAs(t *testing.T, session string, header http.Header, subprotocols ...string) (*relaySocketClient, *http.Response, error) {
	t.Helper()
	dialer := websocket.Dialer{Subprotocols: subprotocols, HandshakeTimeout: testwait.UntilGiveUp(t)}
	conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(rig.server.URL, "http")+relaySocketPath(session), header)
	if err != nil {
		return nil, response, err
	}
	return startRelaySocketClient(t, conn), response, nil
}

func (rig *relaySocketRig) open(t *testing.T, session string) (*relaySocketClient, string) {
	t.Helper()
	return rig.openAs(t, relaySocketPerson, session)
}

func (rig *relaySocketRig) openAs(t *testing.T, person, session string) (*relaySocketClient, string) {
	t.Helper()
	token := "access-token-of-" + session + "-" + t.Name()
	answer := relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject)
	answer.Person = person
	rig.broker.Says(token, answer)
	return rig.openWith(t, session, token), token
}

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

func (rig *relaySocketRig) revoke(token string) {
	rig.broker.Says(token, ciphertoken.Introspection{})
	rig.clock.advance(oauthwire.MaxValidFor + time.Second)
}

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

type relayFrameRead struct {
	Op      string              `json:"op"`
	SID     *int64              `json:"sid"`
	Subject string              `json:"subject"`
	Reply   string              `json:"reply"`
	Headers map[string][]string `json:"headers"`
	Data    string              `json:"data"`
	Code    string              `json:"code"`
	raw     string
}

type relaySocketClient struct {
	t       *testing.T
	conn    *websocket.Conn
	frames  chan relayFrameRead
	pongs   chan time.Time
	closed  chan error
	writeMu sync.Mutex
	giveUp  context.Context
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

func envelopeOf(t *testing.T, frame relayFrameRead) contracts.Envelope {
	t.Helper()
	if frame.Op != "msg" {
		t.Fatalf("the socket sent %s, want a msg", frame.raw)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(frame.data(t), &item); err != nil {
		t.Fatalf("the frame %s carries no envelope: %v", frame.raw, err)
	}
	return item
}

func answer(client *relaySocketClient, frame relayFrameRead) {
	client.pub(frame.Reply, bus.RelayReplyReceived)
	client.pub(frame.Reply, bus.RelayReplyDone)
}

func (c *relaySocketClient) send(frame map[string]any) {
	c.t.Helper()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.conn.WriteJSON(frame); err != nil {
		c.t.Fatalf("send %v: %v", frame, err)
	}
}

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

func (c *relaySocketClient) subscribed(sid int, subject string) {
	c.t.Helper()
	c.sub(sid, subject)
	c.ping()
	testwait.Receive(c.t, "the pong to the ping sent after sub "+strconv.Itoa(sid)+" of "+subject, c.pongs)
}

func (c *relaySocketClient) subscribeOwn(session string) {
	c.t.Helper()
	c.subscribed(1, bus.DeliverSubject(session))
}

func (c *relaySocketClient) pub(subject, data string) {
	c.t.Helper()
	c.send(map[string]any{"op": "pub", "subject": subject, "data": base64.StdEncoding.EncodeToString([]byte(data))})
}

func (c *relaySocketClient) ping() {
	c.t.Helper()
	if err := c.pingInWait(); err != nil {
		c.t.Fatalf("send a ping: %v", err)
	}
}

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

func (c *relaySocketClient) closeQueued() {
	c.t.Helper()
	testwait.Until(c.t, "the reader to read the server's close", func() (int, bool) {
		queued := len(c.closed)
		return queued, queued == 1
	})
}

func (c *relaySocketClient) none(window time.Duration, what string) {
	c.t.Helper()
	select {
	case frame := <-c.frames:
		c.t.Fatalf("%s: the socket sent %s within %s, want nothing", what, frame.raw, window)
	case <-time.After(window):
	}
}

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

func (f relayFrameRead) sid(t *testing.T) int64 {
	t.Helper()
	if f.SID == nil {
		t.Fatalf("the frame %s names no sid", f.raw)
	}
	return *f.SID
}

func (f relayFrameRead) data(t *testing.T) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(f.Data)
	if err != nil {
		t.Fatalf("the frame %s carries data that is not base64: %v", f.raw, err)
	}
	return data
}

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

func (rig *relaySocketRig) holds(session string) int {
	rig.sockets.mu.Lock()
	defer rig.sockets.mu.Unlock()
	return len(rig.sockets.open[session])
}

func (rig *relaySocketRig) callerRecords() int {
	rig.sockets.mu.Lock()
	defer rig.sockets.mu.Unlock()
	return len(rig.sockets.callers)
}

func relayFrameReceipt(session string) string {
	return bus.SessionReplySubject(bus.RelayReplyPrefix+"edge-rows.rows", session)
}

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

func (rig *relaySocketRig) dialStalled(t *testing.T, session, token string) (*websocket.Conn, *relaySocket) {
	t.Helper()
	return rig.dialSubscribed(t, session, token, &websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: testwait.UntilGiveUp(t)})
}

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

func (rig *relaySocketRig) dialCounted(t *testing.T, session, token string) (*websocket.Conn, *countedConn, *relaySocket) {
	t.Helper()
	dialer, counted := countingDialer(testwait.UntilGiveUp(t))
	conn, socket := rig.dialSubscribed(t, session, token, dialer)
	return conn, counted(), socket
}

func flood(t *testing.T, url, session string, n int) {
	t.Helper()
	if err := publishFlood(t, url, session, n).FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the frames: %v", err)
	}
}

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
