package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	relaySocketProject      = "PRIV"
	relaySocketOtherProject = "INFRA"
	relaySocketPerson       = "outside@example.com"
	relaySocketTestCheck    = 100 * time.Millisecond
)

type relaySocketRig struct {
	owner    *relayRig
	client   *bus.Client
	sockets  *relaySockets
	server   *httptest.Server
	dispatch *relayTestDispatch
	logs     *cmdtest.LockedBuffer
	proxy    *testnats.Proxy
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
	held                      *heldWrites
	newExpiryTimer            func(time.Duration) clock.Timer
	connectOptions            []bus.ConnectOption
	now                       func() time.Time
	clock                     *clocktest.Fake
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

func withSocketNow(now func() time.Time) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.now = now }
}

func withSocketClock(clock *clocktest.Fake) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.clock = clock }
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

func withHeldWrites(held *heldWrites) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.held = held }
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
	grant, err := newEdgeGrant("edge-a", metrics.New())
	if err != nil {
		t.Fatalf("the owner's edge grant: %v", err)
	}
	owner := newRelayRigUnownedAs(t, relayPauseFirst, relayPauseMax, grant)
	owner.deps.known = openKnownSessionsOn(t, owner.harness.client.Conn, time.Now)
	owner.deps.delivery.edge = grant
	owner.relays.setOwned(true)

	url := owner.url
	var proxy *testnats.Proxy
	if config.natsLatency > 0 || config.proxied {
		proxy = testnats.StartProxy(t, url)
		url = proxy.URL()
	}
	rig := newRelaySocketReplica(t, url, owner.relays.sessions, config)
	if config.natsLatency > 0 {
		proxy.SetLatency(config.natsLatency)
	}
	rig.owner, rig.proxy = owner, proxy
	return rig
}

func newRelaySocketReplica(t *testing.T, url string, sessions *session.SessionRegistry, config relaySocketRigConfig) *relaySocketRig {
	t.Helper()
	client, err := bus.Connect([]string{url}, config.connectOptions...)
	if err != nil {
		t.Fatalf("connect the socket's replica: %v", err)
	}
	t.Cleanup(client.Close)

	dispatch := newRelayTestDispatch(t)
	admission := agenttoken.Options{DispatchURL: dispatch.server.URL, HTTPClient: dispatch.server.Client()}
	if config.clock != nil {
		admission.Clock = config.clock
	}
	tokens := agenttoken.New(admission)

	logs := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the socket replica's log:\n%s", logs.String())
		}
	})
	logger := logging.NewWithWriter("edge-b", logs)
	sockets := newRelaySockets(client, tokens, sessions, logger)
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
	if config.now != nil {
		sockets.now = config.now
	}
	if config.clock != nil {
		sockets.now, sockets.newExpiryTimer = config.clock.Now, config.clock.NewTimer
	}
	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{client: client, relaySockets: sockets}, "edge-b", logger)
	server := httptest.NewUnstartedServer(apiAuth(listenerAPIAuth{edgeTokens: tokens, logger: logger}, routes))
	if config.held != nil {
		server.Listener = config.held.listen(server.Listener)
	}
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(sockets.stop)
	return &relaySocketRig{
		client: client, sockets: sockets, server: server,
		dispatch: dispatch, logs: logs,
	}
}

type relayTestDispatch struct {
	server  *httptest.Server
	mu      sync.Mutex
	answers map[string]edgeTokenAnswer
	status  map[string]int
}

func newRelayTestDispatch(t *testing.T) *relayTestDispatch {
	t.Helper()
	d := &relayTestDispatch{answers: make(map[string]edgeTokenAnswer), status: make(map[string]int)}
	d.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/whoami" {
			http.NotFound(w, r)
			return
		}
		raw, _ := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
		d.mu.Lock()
		answer, ok := d.answers[raw]
		status := d.status[raw]
		d.mu.Unlock()
		switch {
		case status != 0:
			w.WriteHeader(status)
		case !ok:
			w.WriteHeader(http.StatusUnauthorized)
		default:
			_ = json.NewEncoder(w).Encode(answer)
		}
	}))
	t.Cleanup(d.server.Close)
	return d
}

func (d *relayTestDispatch) answer(token string, answer edgeTokenAnswer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answers[token] = answer
	delete(d.status, token)
}

func (d *relayTestDispatch) refuse(token string, status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status[token] = status
}

func (d *relayTestDispatch) mint(session, owner string, projects ...string) string {
	token := testAgentToken()
	d.answer(token, edgeTokenAnswer{Kind: "agent", Owner: owner, TokenID: "token-" + session, Projects: append([]string{}, projects...)})
	return token
}

func socketTestSubject(session string) string {
	return "notifications.envoy.deliver.token-" + session + "." + session
}

func (rig *relaySocketRig) register(t *testing.T, session, token string, topics ...string) {
	t.Helper()
	rig.registerEpoch(t, session, token, "epoch-1", topics...)
}

func (rig *relaySocketRig) registerEpoch(t *testing.T, session, token, epoch string, topics ...string) {
	t.Helper()
	route := apiAuth(listenerAPIAuth{edgeTokens: rig.sockets.tokens, logger: rig.owner.relays.logger}, rig.owner.mux)
	rr := httptest.NewRecorder()
	route.ServeHTTP(rr, edgeAgentRequest(http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(session, epoch, topics...)))
	if rr.Code != http.StatusOK {
		t.Fatalf("register %s: %d %s", session, rr.Code, rr.Body.String())
	}
}

func relaySocketPath(session string) string { return "/v1/sessions/" + session + "/relay" }

func (rig *relaySocketRig) upgradeHeader(t *testing.T, session, token string) http.Header {
	return http.Header{"Authorization": {bearerPrefix + token}}
}

func (rig *relaySocketRig) dialAs(t *testing.T, session string, header http.Header, subprotocols ...string) (*relaySocketClient, *http.Response, error) {
	t.Helper()
	dialer := websocket.Dialer{Subprotocols: subprotocols, HandshakeTimeout: 5 * time.Second}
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
	token := rig.dispatch.mint(session, person, relaySocketProject)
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
	rig.dispatch.refuse(token, http.StatusUnauthorized)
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
}

func startRelaySocketClient(t *testing.T, conn *websocket.Conn) *relaySocketClient {
	t.Helper()
	client := &relaySocketClient{t: t, conn: conn, frames: make(chan relayFrameRead, 64), pongs: make(chan time.Time, 8), closed: make(chan error, 1)}
	conn.SetPongHandler(func(string) error {
		client.pongs <- time.Now()
		return nil
	})
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				client.closed <- err
				return
			}
			frame := relayFrameRead{raw: string(data)}
			if err := json.Unmarshal(data, &frame); err != nil {
				client.closed <- err
				return
			}
			client.frames <- frame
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

func (c *relaySocketClient) subscribeOwn(session string) {
	c.t.Helper()
	c.sub(1, bus.DeliverSubject(session))
	c.ping()
	<-c.pongs
}

func (c *relaySocketClient) pub(subject, data string) {
	c.t.Helper()
	c.send(map[string]any{"op": "pub", "subject": subject, "data": base64.StdEncoding.EncodeToString([]byte(data))})
}

func (c *relaySocketClient) ping() {
	c.t.Helper()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)); err != nil {
		c.t.Fatalf("send a ping: %v", err)
	}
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
	var found *relaySocket
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, func() bool {
		rig.sockets.mu.Lock()
		defer rig.sockets.mu.Unlock()
		for socket := range rig.sockets.open[session] {
			if socket.conn != nil {
				found = socket
				return true
			}
		}
		return false
	}) {
		t.Fatalf("the replica holds no open socket of %s", session)
	}
	return found
}

func (socket *relaySocket) awaitSubscription(t *testing.T) *natsgo.Subscription {
	t.Helper()
	var held *natsgo.Subscription
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, func() bool {
		socket.subsMu.Lock()
		defer socket.subsMu.Unlock()
		for _, sub := range socket.subs {
			held = sub
			return true
		}
		return false
	}) {
		t.Fatalf("the socket of %s took no subscription", socket.session)
	}
	return held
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
	if header == nil {
		header = natsgo.Header{}
	}
	subject := "notifications.dispatch.issue." + relaySocketProject + "." + relaySocketProject + "-1.comment.created"
	header.Set(bus.RelayHeaderSubject, subject)
	msg := &natsgo.Msg{
		Subject: socketTestSubject(session),
		Reply:   relayFrameReceipt(session),
		Header:  header,
		Data:    marshalListenerEnvelope(t, listenerTestEnvelope(subject, "row-"+t.Name())),
	}
	if err := conn.PublishMsg(msg); err != nil {
		t.Fatalf("publish a frame for %s: %v", session, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the frame for %s: %v", session, err)
	}
	return msg
}

func (rig *relaySocketRig) dialStalled(t *testing.T, session, token string) (*websocket.Conn, *relaySocket) {
	t.Helper()
	return rig.dialSubscribed(t, session, token, &websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 5 * time.Second})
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

type countedConn struct {
	net.Conn
	read atomic.Int64
}

func (c *countedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

func (rig *relaySocketRig) dialCounted(t *testing.T, session, token string) (*websocket.Conn, *countedConn, *relaySocket) {
	t.Helper()
	var counted *countedConn
	dialer := &websocket.Dialer{
		Subprotocols:     []string{relaySubprotocol},
		HandshakeTimeout: 5 * time.Second,
		NetDialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			counted = &countedConn{Conn: conn}
			return counted, nil
		},
	}
	conn, socket := rig.dialSubscribed(t, session, token, dialer)
	return conn, counted, socket
}

type heldWrites struct {
	mu        sync.Mutex
	gate      chan struct{}
	waiting   atomic.Int32
	deadlines bool
	match     func([]byte) bool
}

func (held *heldWrites) listen(listener net.Listener) net.Listener {
	return heldListener{Listener: listener, held: held}
}

func (held *heldWrites) hold(t *testing.T) {
	t.Helper()
	held.mu.Lock()
	defer held.mu.Unlock()
	if held.gate == nil {
		held.gate = make(chan struct{})
	}
	t.Cleanup(held.release)
}

func (held *heldWrites) release() {
	held.mu.Lock()
	defer held.mu.Unlock()
	if held.gate != nil {
		close(held.gate)
		held.gate = nil
	}
}

func (held *heldWrites) waitHeld(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int32, bool) {
		waiting := held.waiting.Load()
		return waiting, waiting > 0
	})
}

func (held *heldWrites) current() chan struct{} {
	held.mu.Lock()
	defer held.mu.Unlock()
	return held.gate
}

type heldListener struct {
	net.Listener
	held *heldWrites
}

func (l heldListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return conn, err
	}
	return &heldConn{Conn: conn, held: l.held}, nil
}

type heldConn struct {
	net.Conn
	held     *heldWrites
	mu       sync.Mutex
	deadline time.Time
}

func (c *heldConn) SetDeadline(at time.Time) error {
	c.setWriteDeadline(at)
	return c.Conn.SetDeadline(at)
}

func (c *heldConn) SetWriteDeadline(at time.Time) error {
	c.setWriteDeadline(at)
	return c.Conn.SetWriteDeadline(at)
}

func (c *heldConn) setWriteDeadline(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = at
}

func (c *heldConn) Write(p []byte) (int, error) {
	if gate := c.held.current(); gate != nil && (c.held.match == nil || c.held.match(p)) {
		if c.held.deadlines {
			return c.writeByDeadline(gate, p)
		}
		reached := time.Now()
		c.held.waiting.Add(1)
		<-gate
		c.held.waiting.Add(-1)
		c.mu.Lock()
		deadline := c.deadline
		c.mu.Unlock()
		if !deadline.IsZero() {
			if err := c.Conn.SetWriteDeadline(deadline.Add(time.Since(reached))); err != nil {
				return 0, err
			}
		}
	}
	return c.Conn.Write(p)
}

func (c *heldConn) writeByDeadline(gate chan struct{}, p []byte) (int, error) {
	c.mu.Lock()
	deadline := c.deadline
	c.mu.Unlock()
	var expired <-chan time.Time
	if !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		expired = timer.C
	}
	c.held.waiting.Add(1)
	select {
	case <-gate:
		c.held.waiting.Add(-1)
		return c.Conn.Write(p)
	case <-expired:
		c.held.waiting.Add(-1)
		return 0, &net.OpError{Op: "write", Net: c.LocalAddr().Network(), Source: c.LocalAddr(), Addr: c.RemoteAddr(), Err: os.ErrDeadlineExceeded}
	}
}

func awaitControlWriteWaiting(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		for n == len(buf) {
			buf = make([]byte, 2*len(buf))
			n = runtime.Stack(buf, true)
		}
		for _, goroutine := range strings.Split(string(buf[:n]), "\n\n") {
			header, _, _ := strings.Cut(goroutine, "\n")
			if strings.Contains(header, "[select") && strings.Contains(goroutine, "gorilla/websocket.(*Conn).WriteControl(") {
				return header, true
			}
		}
		return "no goroutine waits in WriteControl", false
	})
}

func flood(t *testing.T, url, session string, n int) {
	t.Helper()
	publisher := testnats.Connect(t, url)
	data := bytes.Repeat([]byte("x"), 512<<10)
	header := natsgo.Header{bus.RelayHeaderSubject: {"notifications.dispatch.issue." + relaySocketProject + "." + relaySocketProject + "-1.comment.created"}}
	for i := range n {
		if err := publisher.PublishMsg(&natsgo.Msg{Subject: socketTestSubject(session), Reply: relayFrameReceipt(session), Header: header, Data: data}); err != nil {
			t.Fatalf("publish frame %d: %v", i, err)
		}
	}
	if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the frames: %v", err)
	}
}
