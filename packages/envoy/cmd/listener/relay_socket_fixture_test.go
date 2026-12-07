package main

// relay_socket_fixture_test.go is the relay socket's test plumbing, shared by its in-process rows
// (relay_socket_test.go, relay_socket_caller_test.go, relay_socket_reconnect_test.go): the
// in-process rig of an edge replica in front of a shared listener's relay, the session's socket
// client and the frames it decodes, and the helpers that publish a relay frame and read what the
// replica holds.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The project every token of this file's rig sees, and the person each row's tokens act for
// unless the row names another.
const (
	relaySocketProject = "PRIV"
	relaySocketPerson  = "outside-person"
	// relaySocketTestCheck is how often a socket of this file's rig asks Dispatch and the shared
	// listener again: a tenth of a second, so a row that waits for a close waits for it within a
	// second of the answer that ends it.
	relaySocketTestCheck = 100 * time.Millisecond
)

// relaySocketUpstream is a stand-in shared listener at the edge's ENVOY_EDGE_UPSTREAM_URL, which
// answers the edge check of a session (POST /v1/sessions/<session>/edge-check) 200 with no body,
// as edgeCheckHandler writes it for a session bound to the token, or the refusal a row set for
// that session.
type relaySocketUpstream struct {
	server *httptest.Server

	mu       sync.Mutex
	refusals map[string]relaySocketRefusal
}

// relaySocketRefusal is the answer the stand-in shared listener refuses an edge check with.
type relaySocketRefusal struct {
	status int
	body   string
}

func newRelaySocketUpstream(t *testing.T) *relaySocketUpstream {
	t.Helper()
	upstream := &relaySocketUpstream{refusals: map[string]relaySocketRefusal{}}
	routes := http.NewServeMux()
	routes.HandleFunc("POST "+edgeCheckPattern, func(w http.ResponseWriter, r *http.Request) {
		session := r.PathValue("session")
		upstream.mu.Lock()
		refusal, refused := upstream.refusals[session]
		upstream.mu.Unlock()
		if refused {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(refusal.status)
			_, _ = w.Write([]byte(refusal.body))
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	upstream.server = httptest.NewServer(routes)
	t.Cleanup(upstream.server.Close)
	return upstream
}

// refuse has the stand-in answer every edge check of session with status and body from now on.
func (u *relaySocketUpstream) refuse(session string, status int, body string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.refusals[session] = relaySocketRefusal{status: status, body: body}
}

// relaySocketNotBoundBody is the body the shared listener refuses a session another token
// registered with (notBoundRefusal).
const relaySocketNotBoundBody = `{"error":"session ses_x is not one this agent token registered, so a request with this token may not act as it","reason":"session_not_bound"}`

// relaySocketRig is an edge replica over the in-process server, in front of the shared listener
// whose relay holds the session's consumer. The owner is that shared listener's relay, which
// sends an edge-bound session's frames on its token's relay subject (deliverySubjectOf). The
// replica is the edge's gate (edgeGate) and routes (newEdgeMux), with Dispatch a stand-in that
// answers what each row says each token is, the shared listener's edge check a stand-in
// (relaySocketUpstream), and a NATS connection for each pair of a token and a session holding a
// socket (edgeSessionConns) to a server that asks no credential.
type relaySocketRig struct {
	owner    *relayRig
	sockets  *relaySockets
	server   *httptest.Server
	dispatch *edgeAgentDispatch
	upstream *relaySocketUpstream
	clock    *edgeClock
	logs     *cmdtest.LockedBuffer
	// proxy is the replica's way to the server when a row asked for one (withSocketNATSLatency,
	// withSocketNATSProxy), nil otherwise: a row cuts it to make the replica's connections
	// reconnect.
	proxy *testnats.Proxy
	// tokens counts the agent tokens the rig made, so each has an id of its own.
	tokens atomic.Int64
}

// relaySocketRigOption changes how newRelaySocketRig builds the edge's replica.
type relaySocketRigOption func(*relaySocketRigConfig)

type relaySocketRigConfig struct {
	// natsLatency is the round trip the replica's connections are given (a testnats.Proxy with
	// ProxyLatency), so a row can tell a subscribe that reached the server from one that has not
	// yet; none by default.
	natsLatency time.Duration
	// proxied puts the replica's connections behind a proxy with no added latency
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
	// held, when set, is the gate every connection the replica's server accepts writes through
	// (heldWrites), which a row holds to hold a socket's writer inside a write.
	held *heldWrites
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

// withCloseGrace raises how long a closed socket waits for its close frame to be written
// (relaySockets.closeGrace, relaySocketCloseGrace by default), so a row reads the order of a close
// and a data frame on the wire with no deadline deciding it.
func withCloseGrace(grace time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.closeGrace = grace }
}

// withWriteWait raises how long one data frame's write and one ping's may take
// (relaySockets.writeWait, relaySocketWriteWait by default), so a row that holds its client's
// reads decides nothing by that deadline.
func withWriteWait(wait time.Duration) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.writeWait = wait }
}

// withHeldWrites has every connection the replica accepts write through held's gate, so a row
// holds a socket's writer inside a write for as long as the row takes (heldWrites).
func withHeldWrites(held *heldWrites) relaySocketRigOption {
	return func(c *relaySocketRigConfig) { c.held = held }
}

// relaySocketPlatformToken stands in for the edge's platform token, which a server that asks no
// credential never reads.
type relaySocketPlatformToken struct{}

func (relaySocketPlatformToken) Read() (string, error) { return "edge-platform-token", nil }

func newRelaySocketRig(t *testing.T, options ...relaySocketRigOption) *relaySocketRig {
	t.Helper()
	config := relaySocketRigConfig{checkEvery: relaySocketTestCheck}
	for _, option := range options {
		option(&config)
	}
	owner := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	// An edge registration reads the session's known-session record first (register).
	known := openKnownSessionsOn(t, owner.harness.client.Conn, time.Now)
	owner.deps.known, owner.deps.delivery.known, owner.harness.config.known, owner.relays.cfg.known = known, known, known, known
	owner.relays.setOwned(true)

	natsURL := owner.url
	var proxy *testnats.Proxy
	switch {
	case config.natsLatency > 0:
		proxy = testnats.StartProxy(t, natsURL, testnats.ProxyLatency(config.natsLatency))
		natsURL = proxy.URL()
	case config.proxied:
		proxy = testnats.StartProxy(t, natsURL)
		natsURL = proxy.URL()
	}

	rig := &relaySocketRig{owner: owner, proxy: proxy, dispatch: newEdgeAgentDispatch(t), upstream: newRelaySocketUpstream(t),
		clock: &edgeClock{}, logs: &cmdtest.LockedBuffer{}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the edge replica's log:\n%s", rig.logs.String())
		}
	})
	logger := logging.NewWithWriter("edge-b", rig.logs)
	tokens := agenttoken.New(agenttoken.Options{
		DispatchURL: rig.dispatch.URL(),
		HTTPClient:  &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()},
	})
	upstream, err := url.Parse(rig.upstream.server.URL)
	if err != nil {
		t.Fatalf("parse the stand-in shared listener's URL: %v", err)
	}
	forward := newEdgeForward(upstream, relaySocketPlatformToken{}, logger)
	conns := newEdgeSessionConns([]string{natsURL}, relaySocketPlatformToken{}, "edge-b", logger)
	sockets := newRelaySockets(tokens, forward, conns, logger)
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
	sockets.now = rig.clock.now
	gate := newEdgeGate(tokens, logger)
	server := httptest.NewUnstartedServer(gate.wrap(newEdgeMux(forward, http.HandlerFunc(sockets.serve), nil)))
	if config.held != nil {
		server.Listener = config.held.listen(server.Listener)
	}
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(sockets.stop)
	rig.sockets, rig.server = sockets, server
	return rig
}

// relaySocketPath is session's relay socket.
func relaySocketPath(session string) string { return "/v1/sessions/" + session + "/relay" }

// credential is a fresh agent token of person seeing relaySocketProject, which the rig's Dispatch
// accepts from now on.
func (rig *relaySocketRig) credential(t *testing.T, person string) edgeAgentCredential {
	t.Helper()
	credential := newEdgeAgentCredential(t, person, "tok_"+strconv.FormatInt(rig.tokens.Add(1), 10), relaySocketProject)
	rig.dispatch.live(t, credential)
	return credential
}

// upgradeHeader is the upgrade's credential: credential's agent token as its bearer.
func upgradeHeader(credential edgeAgentCredential) http.Header {
	return http.Header{"Authorization": {"Bearer " + credential.token}}
}

// dialAs opens session's relay socket presenting header, offering the subprotocols named, and
// answers the socket (nil when the upgrade was refused) with the upgrade's response.
func (rig *relaySocketRig) dialAs(t *testing.T, session string, header http.Header, subprotocols ...string) (*relaySocketClient, *http.Response, error) {
	t.Helper()
	dialer := websocket.Dialer{Subprotocols: subprotocols, HandshakeTimeout: 5 * time.Second}
	conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(rig.server.URL, "http")+relaySocketPath(session), header)
	if err != nil {
		return nil, response, err
	}
	return startRelaySocketClient(t, conn), response, nil
}

// open is a socket of session opened with a fresh agent token of the rig's person, which it fails
// the test unless the upgrade admits.
func (rig *relaySocketRig) open(t *testing.T, session string) (*relaySocketClient, edgeAgentCredential) {
	t.Helper()
	return rig.openAs(t, relaySocketPerson, session)
}

// openAs is open with a token of person.
func (rig *relaySocketRig) openAs(t *testing.T, person, session string) (*relaySocketClient, edgeAgentCredential) {
	t.Helper()
	credential := rig.credential(t, person)
	return rig.openWith(t, session, credential), credential
}

// openWith opens session's socket with credential, failing the test unless the upgrade admits it.
func (rig *relaySocketRig) openWith(t *testing.T, session string, credential edgeAgentCredential) *relaySocketClient {
	t.Helper()
	client, response, err := rig.dialAs(t, session, upgradeHeader(credential), relaySubprotocol)
	if err != nil {
		t.Fatalf("open the relay socket of %s with token %s: %v (%s)\n%s", session, credential.id, err, describeUpgrade(response), rig.logs.String())
	}
	if got := client.conn.Subprotocol(); got != relaySubprotocol {
		t.Fatalf("the socket was opened with the subprotocol %q, want %q", got, relaySubprotocol)
	}
	return client
}

// register registers session on the owner, following topics, as the shared listener takes a
// registration the edge forwarded with credential's agent token: the request carries the hold of
// Dispatch's answer for it (withAgentHold), so the session's record binds the token, and the
// owner's relay sends the session's frames on the token's relay subject with the token's receipts.
func (rig *relaySocketRig) register(t *testing.T, credential edgeAgentCredential, session, epoch string, topics ...string) {
	t.Helper()
	recorder := rig.call(t, credential, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, epoch, topics...))
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration of %s with token %s was answered %d: %s", session, credential.id, recorder.Code, recorder.Body.String())
	}
}

// call serves method path with body on the owner, as the shared listener serves a request the
// edge forwarded with credential's agent token: with the hold of Dispatch's answer for it.
func (rig *relaySocketRig) call(t *testing.T, credential edgeAgentCredential, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	held := withAgentHold(t.Context(), credential.caller(time.Now()), allPublicView(), rig.owner.harness.config.logger)
	recorder := httptest.NewRecorder()
	rig.owner.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(held, method, path, strings.NewReader(body)))
	return recorder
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
}

func startRelaySocketClient(t *testing.T, conn *websocket.Conn) *relaySocketClient {
	t.Helper()
	return startRelaySocketClientAhead(t, conn, 64)
}

// startRelaySocketClientAhead is startRelaySocketClient whose reader reads at most ahead frames
// past the one the row last took (relaySocketClient.frames), so a row that takes its frames slowly
// reads the socket slowly: with none ahead, the reader holds one frame and the connection's own
// buffers hold the rest of what the socket wrote.
func startRelaySocketClientAhead(t *testing.T, conn *websocket.Conn, ahead int) *relaySocketClient {
	t.Helper()
	client := &relaySocketClient{t: t, conn: conn, frames: make(chan relayFrameRead, ahead), pongs: make(chan time.Time, 8), closed: make(chan error, 1)}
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

// subscribeOwn subscribes session's own relay subject as sid 1, as the client does, and returns
// once a ping sent after the sub has its pong: once the replica holds the subscription.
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

// ping sends a ping, as the client's flush() does.
func (c *relaySocketClient) ping() {
	c.t.Helper()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)); err != nil {
		c.t.Fatalf("send a ping: %v", err)
	}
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

// open fails the test when the socket closes within the window.
func (c *relaySocketClient) stillOpen(window time.Duration, what string) {
	c.t.Helper()
	select {
	case err := <-c.closed:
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
// under any token, failing the test when none is within 5 s.
func (rig *relaySocketRig) openSocket(t *testing.T, session string) *relaySocket {
	t.Helper()
	var found *relaySocket
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, func() bool {
		rig.sockets.mu.Lock()
		defer rig.sockets.mu.Unlock()
		for pair, held := range rig.sockets.open {
			if pair.session != session {
				continue
			}
			for socket := range held {
				if socket.conn != nil {
					found = socket
					return true
				}
			}
		}
		return false
	}) {
		t.Fatalf("the replica holds no open socket of %s", session)
	}
	return found
}

// awaitSubscription is the subscription the socket holds once its client's sub is taken, failing
// the test when it holds none within 5 s.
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

// holds is how many sockets of session the rig's replica holds open, under every token.
func (rig *relaySocketRig) holds(session string) int {
	rig.sockets.mu.Lock()
	defer rig.sockets.mu.Unlock()
	held := 0
	for pair, sockets := range rig.sockets.open {
		if pair.session == session {
			held += len(sockets)
		}
	}
	return held
}

// callerRecords is how many callers the rig's replica keeps a record of (relaySockets.callers).
func (rig *relaySocketRig) callerRecords() int {
	rig.sockets.mu.Lock()
	defer rig.sockets.mu.Unlock()
	return len(rig.sockets.callers)
}

// sessionConn is the NATS connection the rig's replica holds for the pair of credential and
// session, failing the test when it holds none.
func (rig *relaySocketRig) sessionConn(t *testing.T, credential edgeAgentCredential, session string) *natsgo.Conn {
	t.Helper()
	conns := rig.sockets.conns
	conns.mu.Lock()
	held := conns.held[edgePair{token: credential.id, session: session}]
	conns.mu.Unlock()
	if held == nil {
		t.Fatalf("the replica holds no connection of session %s with token %s", session, credential.id)
	}
	<-held.ready
	if held.nc == nil {
		t.Fatalf("the connection of session %s with token %s did not open: %v", session, credential.id, held.err)
	}
	return held.nc
}

// relayFrameReceipt is a receipt subject of a relay frame of session sent under credential's
// token, as the shared listener names one (bus.EdgeSessionReplySubject, edgeReceiptOf): a reply
// inbox, the token's id, the session and a token of its own.
func relayFrameReceipt(t testing.TB, credential edgeAgentCredential, session string) string {
	t.Helper()
	return mustEdgeSubject(t)(bus.EdgeSessionReplySubject(natsgo.NewInbox(), credential.id, session))
}

// relayFrameSubject is the subject a relay frame of session bound to credential's token is sent
// on (bus.EdgeDeliverSubject), the one its socket subscribes.
func relayFrameSubject(t testing.TB, credential edgeAgentCredential, session string) string {
	t.Helper()
	return mustEdgeSubject(t)(bus.EdgeDeliverSubject(credential.id, session))
}

// mustEdgeSubject is a check of an edge-bound session's subject builder (bus.EdgeDeliverSubject,
// bus.EdgeSessionReplySubject) given ids that are subject tokens: it fails t on the builder's
// error and answers the subject.
func mustEdgeSubject(t testing.TB) func(string, error) string {
	return func(subject string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("spell an edge-bound session's subject: %v", err)
		}
		return subject
	}
}

// publishRelayFrame publishes, on the relay subject of session bound to credential's token, a
// message shaped as a relay frame - its receipt subject a receipt of that session's under that
// token (relayFrameReceipt) - carrying header and the relay's Envoy-Subject, set on header itself:
// an event of relaySocketProject, as the shared listener's relay sends one.
func publishRelayFrame(t *testing.T, url string, credential edgeAgentCredential, session string, header natsgo.Header) *natsgo.Msg {
	t.Helper()
	conn := testnats.Connect(t, url)
	if header == nil {
		header = natsgo.Header{}
	}
	subject := "notifications.dispatch.issue." + relaySocketProject + "." + relaySocketProject + "-1.comment.created"
	header.Set(relayHeaderSubject, subject)
	msg := &natsgo.Msg{
		Subject: relayFrameSubject(t, credential, session),
		Reply:   relayFrameReceipt(t, credential, session),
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

// dialStalled opens session's socket with credential on a client that reads nothing, subscribes
// the session's relay subject as sid 1, and answers the client's connection and the replica's
// socket once the replica holds its subscription.
func (rig *relaySocketRig) dialStalled(t *testing.T, session string, credential edgeAgentCredential) (*websocket.Conn, *relaySocket) {
	t.Helper()
	return rig.dialSubscribed(t, session, credential, &websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 5 * time.Second})
}

// dialSubscribed opens session's socket with credential through dialer, which the row reads
// itself, subscribes the session's relay subject as sid 1, and answers the client's connection
// and the replica's socket once the replica holds its subscription.
func (rig *relaySocketRig) dialSubscribed(t *testing.T, session string, credential edgeAgentCredential, dialer *websocket.Dialer) (*websocket.Conn, *relaySocket) {
	t.Helper()
	conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(rig.server.URL, "http")+relaySocketPath(session), upgradeHeader(credential))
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

// countedConn is a client's connection that counts what it has read.
type countedConn struct {
	net.Conn
	read atomic.Int64
}

func (c *countedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

// dialCounted opens session's socket with credential on a client that counts what it reads
// (countedConn), subscribes the session's relay subject as sid 1 (dialSubscribed), and answers the
// client's connection, its countedConn and the replica's socket once the replica holds its
// subscription.
func (rig *relaySocketRig) dialCounted(t *testing.T, session string, credential edgeAgentCredential) (*websocket.Conn, *countedConn, *relaySocket) {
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
	conn, socket := rig.dialSubscribed(t, session, credential, dialer)
	return conn, counted, socket
}

// heldWrites wraps the socket replica's listener (withHeldWrites) so a row can hold a socket's
// writer inside a write, as a client that reads nothing holds it, and know that it stays held until
// the row lets it go: the shape of internal/dispatch/api's heldWrites. gorilla/websocket holds its
// connection's write lock for the whole of each write to the connection, so a writer held at the
// gate holds that lock, and a close or a ping (WriteControl) waits for it. Holding the writer with
// TCP backpressure instead (a client that reads nothing, through the least buffers the kernel
// allows) holds the lock only while the kernel blocks a write: between two fragments of a frame the
// writer holds no lock, and a close or a ping that comes then takes it at once.
type heldWrites struct {
	mu sync.Mutex
	// gate is open (nil) or, while the row holds writes, the channel release closes.
	gate chan struct{}
	// waiting counts the writes waiting at the gate.
	waiting atomic.Int32
}

// listen is newRelaySocketRig's: every connection the server accepts writes through the gate.
func (held *heldWrites) listen(listener net.Listener) net.Listener {
	return heldListener{Listener: listener, held: held}
}

// hold makes every write the server starts from now on wait at the gate until release, however
// long the row takes to release it. The row's cleanup releases it, ahead of the rig's, so no
// socket's writer is left waiting at the gate.
func (held *heldWrites) hold(t *testing.T) {
	t.Helper()
	held.mu.Lock()
	defer held.mu.Unlock()
	if held.gate == nil {
		held.gate = make(chan struct{})
	}
	t.Cleanup(held.release)
}

// release lets every waiting write through and opens the gate.
func (held *heldWrites) release() {
	held.mu.Lock()
	defer held.mu.Unlock()
	if held.gate != nil {
		close(held.gate)
		held.gate = nil
	}
}

// waitHeld returns once a write waits at the gate, bounded only by the test binary's deadline: from
// then on its writer holds the connection's write lock until release.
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

// heldConn is one accepted connection whose writes wait at the gate. A write waits there for the
// row's release alone: the write deadline the writer set moves on by the time the write waited, so
// a release later than that deadline still lets the write through rather than failing it.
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
	if gate := c.held.current(); gate != nil {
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

// awaitControlWriteWaiting returns once a goroutine of the process waits in gorilla/websocket's
// WriteControl for its connection's write lock (blocked in its select), bounded only by the test
// binary's deadline: a close or a ping is then queued for that lock, so it is handed the lock the
// moment the write holding it lets go (a send on a channel a receiver waits on passes to that
// receiver). The wait comes only while the lock is held, so the row holds the socket's writer
// inside a write (heldWrites) before the close or the ping comes. The row's socket must be the
// only one of the process with a control frame to write.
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

// flood publishes n relay frames of 512 KiB on the relay subject of session bound to
// credential's token, far more than a connection's buffers hold when n is in the tens, and returns
// once the server holds them.
func flood(t *testing.T, url string, credential edgeAgentCredential, session string, n int) {
	t.Helper()
	publisher := testnats.Connect(t, url)
	data := bytes.Repeat([]byte("x"), 512<<10)
	header := natsgo.Header{relayHeaderSubject: {"notifications.dispatch.issue." + relaySocketProject + "." + relaySocketProject + "-1.comment.created"}}
	for i := range n {
		if err := publisher.PublishMsg(&natsgo.Msg{Subject: relayFrameSubject(t, credential, session), Reply: relayFrameReceipt(t, credential, session), Header: header, Data: data}); err != nil {
			t.Fatalf("publish frame %d: %v", i, err)
		}
	}
	if err := publisher.Flush(); err != nil {
		t.Fatalf("flush the frames: %v", err)
	}
}

// awaitBlockedWrite returns once socket holds a frame behind the one it is writing to its
// client, failing the test when it never does within 10 s.
func awaitBlockedWrite(t *testing.T, socket *relaySocket) {
	t.Helper()
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, func() bool {
		frames, _ := socket.held()
		return frames > 1
	}) {
		t.Fatal("the socket never held a frame behind the one it was writing")
	}
}
