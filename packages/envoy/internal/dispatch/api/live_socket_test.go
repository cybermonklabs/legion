package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type liveSocketRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	host     string
	url      string
	stop     context.CancelFunc
}

func newLiveSocketRig(t *testing.T, options testServerOptions, listen func(net.Listener) net.Listener) *liveSocketRig {
	t.Helper()
	lifetime, stop := context.WithCancel(t.Context())
	options.lifetime = lifetime
	handler, database, _, served := newRegisteredTestServer(t, options)
	httpServer := httptest.NewUnstartedServer(handler)
	if listen != nil {
		httpServer.Listener = listen(httpServer.Listener)
	}
	httpServer.Start()
	testcleanup.Add(t, httpServer.Close)
	host := strings.TrimPrefix(httpServer.URL, "http://")
	return &liveSocketRig{handler: handler, database: database, served: served, host: host, url: "ws://" + host + "/ws/live", stop: stop}
}

func (rig *liveSocketRig) hubOnClock(fake *clocktest.Fake) *hubRig {
	clock := &fakeHubClock{on: fake, fake: fake}
	hub := &hubRig{
		handler: rig.handler, database: rig.database, deps: rig.served.deps,
		hub: rig.served.deliveryHub, relay: rig.served.eventRelay,
		hubStore: rig.served.deps.System, hubRequests: rig.served.deps.Store, clock: clock,
	}
	hub.hub.clock = clock
	hub.observeHub()
	return hub
}

func deliverySubscribe(sub string, view DeliveryLiveView) LiveSubscribe {
	return LiveSubscribe{Type: "subscribe", Sub: sub, View: LiveView{DeliveryLiveView: view}}
}

func asUser(login string) http.Header { return http.Header{"X-Dispatch-User": {login}} }

func withBearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

func (rig *liveSocketRig) sockets(t *testing.T, n int) []*liveSocket {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d live sockets open on the server", n), func() ([]*liveSocket, bool) {
		open := rig.served.liveSockets.all()
		return open, len(open) == n
	})
}

type socketClient struct {
	conn     *gws.Conn
	frames   chan []byte
	ended    chan struct{}
	err      error
	database *store.Store
}

func newSocketClient(conn *gws.Conn) *socketClient {
	return &socketClient{conn: conn, frames: make(chan []byte, 4096), ended: make(chan struct{})}
}

func (rig *liveSocketRig) open(t *testing.T, dialer *gws.Dialer, header http.Header) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, dialer, rig.url, header).servedBy(rig.database)
}

func (rig *liveSocketRig) openBuild(t *testing.T, dialer *gws.Dialer, build string, header http.Header) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, dialer, liveSocketOfBuild(rig, build), header).servedBy(rig.database)
}

func openLiveSocketAt(t *testing.T, dialer *gws.Dialer, url string, header http.Header) *socketClient {
	t.Helper()
	conn, response, err := dialLive(t, dialer, url, header)
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open %s: %v (%s)", url, err, status)
	}
	testcleanup.Add(t, func() { _ = conn.Close() })
	return newSocketClient(conn)
}

func dialLive(t *testing.T, dialer *gws.Dialer, url string, header http.Header) (*gws.Conn, *http.Response, error) {
	t.Helper()
	if dialer.NetDial != nil && dialer.NetDialContext == nil {
		t.Fatalf("dialLive dials %s with a dialer whose connect takes no context (NetDial), which no cleanup can end; give it NetDialContext", url)
	}
	ctx, stop := context.WithCancel(context.Background())
	unbounded := *dialer
	unbounded.HandshakeTimeout = 0
	connect := (&net.Dialer{}).DialContext
	if dialer.NetDialContext != nil {
		connect = dialer.NetDialContext
	}
	var release func() bool
	unbounded.NetDial = nil
	unbounded.NetDialContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
		conn, err := connect(dialCtx, network, address)
		if err == nil {
			release = context.AfterFunc(ctx, func() { _ = conn.Close() })
		}
		return conn, err
	}
	type dialed struct {
		conn     *gws.Conn
		response *http.Response
		err      error
	}
	answered := make(chan dialed, 1)
	worked := make(chan struct{})
	var mu sync.Mutex
	abandoned := false
	go func() {
		defer close(worked)
		conn, response, err := unbounded.DialContext(ctx, url, header)
		if release != nil {
			release()
		}
		mu.Lock()
		defer mu.Unlock()
		if abandoned && conn != nil {
			_ = conn.Close()
			conn = nil
		}
		answered <- dialed{conn: conn, response: response, err: err}
	}()
	testcleanup.Add(t, func() {
		stop()
		mu.Lock()
		abandoned = true
		select {
		case got := <-answered:
			if got.conn != nil {
				_ = got.conn.Close()
			}
		default:
		}
		mu.Unlock()
		testwait.Receive(t, "the dial's goroutine to return once its context ended", worked)
	})
	got := testwait.Receive(t, "the server's answer to the upgrade of "+url, answered)
	return got.conn, got.response, got.err
}

func (rig *liveSocketRig) dial(t *testing.T, header http.Header) *socketClient {
	t.Helper()
	return rig.open(t, gws.DefaultDialer, header).read()
}

func (rig *liveSocketRig) dialBuild(t *testing.T, build string, header http.Header) *socketClient {
	t.Helper()
	return rig.openBuild(t, gws.DefaultDialer, build, header).read()
}

func (rig *liveSocketRig) refused(t *testing.T, header http.Header) int {
	t.Helper()
	return rig.refusedBuild(t, "", header)
}

func (rig *liveSocketRig) refusedBuild(t *testing.T, build string, header http.Header) int {
	t.Helper()
	conn, response, err := dialLive(t, gws.DefaultDialer, liveSocketOfBuild(rig, build), header)
	if err == nil {
		_ = conn.Close()
		t.Fatal("the upgrade succeeded; want it refused")
	}
	if response == nil {
		t.Fatalf("dial: %v, with no response", err)
	}
	return response.StatusCode
}

func (c *socketClient) read() *socketClient {
	go func() {
		defer close(c.ended)
		for {
			kind, data, err := c.conn.ReadMessage()
			if err != nil {
				c.err = err
				return
			}
			if kind != gws.TextMessage {
				c.err = fmt.Errorf("a message of kind %d", kind)
				return
			}
			c.frames <- data
		}
	}()
	return c
}

func (c *socketClient) send(t *testing.T, frame any) {
	t.Helper()
	data, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode %T: %v", frame, err)
	}
	c.sendText(t, data)
}

func (c *socketClient) sendText(t *testing.T, data []byte) {
	t.Helper()
	if err := c.conn.WriteMessage(gws.TextMessage, data); err != nil {
		t.Fatalf("send %.120s: %v", data, err)
	}
}

func (c *socketClient) take(t *testing.T, what string) []byte {
	t.Helper()
	arrived := testwait.Receive(t, what, c.arrivalOf(true))
	if arrived.ended {
		t.Fatalf("the socket ended (%v) waiting for %s", arrived.err, what)
	}
	return arrived.data
}

func (c *socketClient) next(t *testing.T, what string) any {
	t.Helper()
	for {
		frame := decodeSocketFrame(t, c.take(t, what))
		if _, beat := frame.(LiveHeartbeat); !beat {
			return frame
		}
	}
}

type socketArrival struct {
	data  []byte
	ended bool
	err   error
}

func (c *socketClient) arrival() <-chan socketArrival { return c.arrivalOf(false) }

func (c *socketClient) arrivalOf(heartbeats bool) <-chan socketArrival {
	arrived := make(chan socketArrival, 1)
	deliver := func(data []byte) bool {
		var head struct {
			Type string `json:"type"`
		}
		if !heartbeats && json.Unmarshal(data, &head) == nil && head.Type == "heartbeat" {
			return false
		}
		arrived <- socketArrival{data: data}
		return true
	}
	go func() {
		for {
			select {
			case data := <-c.frames:
				if deliver(data) {
					return
				}
			case <-c.ended:
				for {
					select {
					case data := <-c.frames:
						if deliver(data) {
							return
						}
					default:
						arrived <- socketArrival{ended: true, err: c.err}
						return
					}
				}
			}
		}
	}()
	return arrived
}

func (c *socketClient) snapshot(t *testing.T, sub string) DeliveryLiveSnapshot {
	t.Helper()
	what := "the snapshot of " + sub
	arrived := firstAnswer(t, what, c.arrival())
	if arrived.ended {
		t.Fatalf("the socket ended (%v) waiting for %s", arrived.err, what)
	}
	frame := decodeSocketFrame(t, arrived.data)
	snapshot, ok := frame.(DeliveryLiveSnapshot)
	if !ok || snapshot.Sub != sub {
		t.Fatalf("frame = %+v, want the snapshot of %s", frame, sub)
	}
	return snapshot
}

func (c *socketClient) delta(t *testing.T, sub string) DeliveryLiveDelta {
	t.Helper()
	frame := c.next(t, "a delta of "+sub)
	delta, ok := frame.(DeliveryLiveDelta)
	if !ok || delta.Sub != sub {
		t.Fatalf("frame = %+v, want a delta of %s", frame, sub)
	}
	return delta
}

func (c *socketClient) refusal(t *testing.T, sub, code string) LiveError {
	t.Helper()
	frame := c.next(t, code+" for "+strconv.Quote(sub))
	refusal, ok := frame.(LiveError)
	if !ok || refusal.Sub != sub || refusal.Code != code {
		t.Fatalf("frame = %+v, want %s for %q", frame, code, sub)
	}
	return refusal
}

func (c *socketClient) refusals(t *testing.T, code string, subs ...string) {
	t.Helper()
	waiting := make(map[string]bool, len(subs))
	for _, sub := range subs {
		waiting[sub] = true
	}
	for len(waiting) > 0 {
		switch frame := decodeSocketFrame(t, c.take(t, code+" for each of "+strings.Join(subs, ", "))).(type) {
		case LiveHeartbeat:
		case LiveError:
			if frame.Code != code || !waiting[frame.Sub] {
				t.Fatalf("frame = %+v, want %s for one of %v not yet refused", frame, code, subs)
			}
			delete(waiting, frame.Sub)
		default:
			t.Fatalf("frame = %+v, want %s for one of %v", frame, code, subs)
		}
	}
}

func (c *socketClient) event(t *testing.T, sub string) LiveEventFrame {
	t.Helper()
	frame := c.next(t, "an event of "+sub)
	event, ok := frame.(LiveEventFrame)
	if !ok || event.Sub != sub {
		t.Fatalf("frame = %+v, want an event of %s", frame, sub)
	}
	return event
}

func (c *socketClient) quiet(t *testing.T, within time.Duration, why, what string) {
	t.Helper()
	testwait.Span(t, within, why)
	c.sentNothingUnread(t, what)
}

func (c *socketClient) sentNothingUnread(t *testing.T, what string) {
	t.Helper()
	for {
		select {
		case data := <-c.frames:
			if _, beat := decodeSocketFrame(t, data).(LiveHeartbeat); !beat {
				t.Fatalf("%s: the socket sent %.200s", what, data)
			}
		default:
			if !c.open() {
				t.Fatalf("%s: the socket ended (%v)", what, c.err)
			}
			return
		}
	}
}

func (c *socketClient) closeError(t *testing.T) *gws.CloseError {
	t.Helper()
	c.awaitEnd(t)
	var closed *gws.CloseError
	if !errors.As(c.err, &closed) {
		t.Fatalf("the socket ended with %v, which carries no close code", c.err)
	}
	return closed
}

func (c *socketClient) closeCode(t *testing.T) (code, messages int) {
	t.Helper()
	messages = c.awaitEnd(t)
	var closed *gws.CloseError
	if errors.As(c.err, &closed) {
		return closed.Code, messages
	}
	t.Logf("the socket ended with an error that carries no close code: %v", c.err)
	return 0, messages
}

func (c *socketClient) awaitEnd(t *testing.T) int {
	t.Helper()
	messages := 0
	return testwait.Until(t, "the socket's end (messages taken so far)", func() (int, bool) {
		for {
			select {
			case <-c.frames:
				messages++
			case <-c.ended:
				return messages + len(c.frames), true
			default:
				return messages, false
			}
		}
	})
}

func (c *socketClient) open() bool {
	select {
	case <-c.ended:
		return false
	default:
		return true
	}
}

func decodeSocketFrame(t *testing.T, data []byte) any {
	t.Helper()
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		t.Fatalf("a frame that is not a JSON object: %.200s: %v", data, err)
	}
	switch head.Type {
	case "snapshot":
		return decodeSocketFrameAs[DeliveryLiveSnapshot](t, data)
	case "delta":
		return decodeSocketFrameAs[DeliveryLiveDelta](t, data)
	case "freshness":
		return decodeSocketFrameAs[DeliveryLiveFreshness](t, data)
	case "error":
		return decodeSocketFrameAs[LiveError](t, data)
	case "heartbeat":
		return decodeSocketFrameAs[LiveHeartbeat](t, data)
	case "events_start":
		return decodeSocketFrameAs[LiveEventsStart](t, data)
	case "event":
		return decodeSocketFrameAs[LiveEventFrame](t, data)
	case "agent":
		return decodeSocketFrameAs[LiveAgentFrame](t, data)
	case "ended":
		return decodeSocketFrameAs[LiveEnded](t, data)
	}
	t.Fatalf("a frame of no known type: %.200s", data)
	return nil
}

func decodeSocketFrameAs[T any](t *testing.T, data []byte) T {
	t.Helper()
	var frame T
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&frame); err != nil {
		t.Fatalf("decode %T from %.200s: %v", frame, data, err)
	}
	return frame
}

func mintAgentToken(t *testing.T, handler http.Handler) agentTokenResponse {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "delivery-probe"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("mint an agent token: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[agentTokenResponse](t, response)
}

func hubConnCount(hub *deliveryHub) int {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if hub.generation == nil {
		return 0
	}
	return len(hub.generation.conns)
}

type heldWrites struct {
	mu      sync.Mutex
	gate    chan struct{}
	passing atomic.Int32
	waiting atomic.Int32
}

func (held *heldWrites) listen(listener net.Listener) net.Listener {
	return heldListener{Listener: listener, held: held}
}

func (held *heldWrites) hold(t *testing.T) {
	t.Helper()
	held.holdAfter(t, 0)
}

func (held *heldWrites) holdAfter(t *testing.T, writesOfEach int32) {
	t.Helper()
	held.mu.Lock()
	defer held.mu.Unlock()
	held.passing.Store(writesOfEach)
	if held.gate == nil {
		held.gate = make(chan struct{})
	}
	testcleanup.Add(t, held.release)
}

func (held *heldWrites) release() {
	held.mu.Lock()
	defer held.mu.Unlock()
	if held.gate != nil {
		close(held.gate)
		held.gate = nil
	}
}

func (held *heldWrites) waitHeld(t *testing.T, socket *liveSocket) {
	t.Helper()
	waitUntil(t, "the writer held with the stream queue full", func() bool {
		return held.waiting.Load() > 0 && streamFull(socket)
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
	passed   atomic.Int32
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
	if gate := c.held.current(); gate != nil && c.passed.Add(1) > c.held.passing.Load() {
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

func streamFull(socket *liveSocket) bool {
	return cap(socket.stream) > 0 && len(socket.stream) == cap(socket.stream)
}

type servedCloseFrames struct {
	mu    sync.Mutex
	conns []*closeFrameConn
}

func (frames *servedCloseFrames) listen(listener net.Listener) net.Listener {
	return closeFrameListener{Listener: listener, frames: frames}
}

func (frames *servedCloseFrames) wroteCloseFrame(n int) bool {
	frames.mu.Lock()
	defer frames.mu.Unlock()
	return n < len(frames.conns) && frames.conns[n].closeFrame
}

type closeFrameListener struct {
	net.Listener
	frames *servedCloseFrames
}

func (l closeFrameListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return conn, err
	}
	recorded := &closeFrameConn{Conn: conn, frames: l.frames}
	l.frames.mu.Lock()
	l.frames.conns = append(l.frames.conns, recorded)
	l.frames.mu.Unlock()
	return recorded, nil
}

type closeFrameConn struct {
	net.Conn
	frames     *servedCloseFrames
	closeFrame bool
}

// Write records the server's close frame as it starts to write it. gorilla writes a control frame
// in one Write, its first byte the FIN bit and the opcode; no data frame's write starts with that
// byte, and a JSON payload written on its own starts with '{'.
func (c *closeFrameConn) Write(p []byte) (int, error) {
	if len(p) > 0 && p[0] == 0x80|gws.CloseMessage {
		c.frames.mu.Lock()
		c.closeFrame = true
		c.frames.mu.Unlock()
	}
	return c.Conn.Write(p)
}

// A delivery subscribe answers a fresh read's snapshot, and a merge after it reaches the page as
// a delta that lands on a fresh read's body, even when the initial event feed arrives after the
// merge's change mark. passQuiet settles that feed and every mark before the one clock move, so no
// feed mark can postpone the recompute past it. The hub shares the server's fake through
// fakeHubClock, whose arm and move take the same lock, so the move cannot split a timer's read and arm.
func TestTheDeliverySocketAnswersASubscribeWithASnapshot(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	fake := clocktest.New(now)
	rig := newLiveSocketRig(t, testServerOptions{clock: fake}, nil)
	hub := rig.hubOnClock(fake)
	seedHubSettings(t, rig.database)
	upsertPR(t, rig.database, hubPR(1, now.Add(-3*time.Hour)))
	release := holdEventWrite(t, rig.database)
	createHubIssue(t, rig.handler, map[string]any{"title": "Ship widgets"})

	client := rig.dialBuild(t, "dev", asUser("alice"))
	client.send(t, deliverySubscribe("t", timelineRange(now.Add(-48*time.Hour), now, "")))
	snapshot := client.snapshot(t, "t")
	requireSameBody(t, "the socket's snapshot", snapshot.Body, freshViewBody(t, rig.handler, rig.database, deliveryLiveTimeline, snapshot.Body, ""))
	if _, ok := snapshot.Revs.Items["prs"]["acme/widgets#1"]; !ok {
		t.Fatalf("the snapshot's revisions %v hold no revision of acme/widgets#1", snapshot.Revs.Items)
	}

	upsertPR(t, rig.database, hubPR(2, now.Add(-2*time.Hour)))
	head, err := delivery.ChangesHead(t.Context(), rig.database.Pool)
	if err != nil {
		t.Fatalf("read the newest delivery change after the merge: %v", err)
	}
	hub.waitChangeCursor(t, head.Seq)
	if hub.count(0, noteIs("events seeded")) != 0 {
		t.Fatal("the initial event feed was seeded while the event write was held. The hold did not outlast the merge's change mark")
	}
	release()
	hub.passQuiet(t)
	delta := client.delta(t, "t")
	if got := liveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#2"}) {
		t.Fatalf("the merge's delta upserts %v, want acme/widgets#2", got)
	}
	requireLandsOnRead(t, rig.handler, rig.database, deliveryLiveTimeline, snapshot.Body, delta, "")
}

func TestAnUnauthenticatedUpgradeIsRefused(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	for name, header := range map[string]http.Header{
		"no credential":     nil,
		"an unknown bearer": withBearer("not-a-token"),
	} {
		if status := rig.refused(t, header); status != http.StatusUnauthorized {
			t.Errorf("%s: the upgrade answered %d, want 401", name, status)
		}
	}
	if open := rig.served.liveSockets.all(); len(open) != 0 {
		t.Fatalf("%d sockets open after refused upgrades", len(open))
	}
}

// The delivery hub reads each view as its subscriber, and it never answers a subscriber that carries no credential, so
// no such caller may hold a socket. GET /ws/live is no row of the table that
// TestTheGateRefusesACallerThatCarriesNoCredential walks.
func TestAnUpgradeWhoseCallerCarriesNoCredentialIsRefused(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	upgrade := func(caller model.Actor) (bool, *httptest.ResponseRecorder) {
		admitted := false
		handler := served.liveSocketHandler(func(http.ResponseWriter, *http.Request) { admitted = true })
		decided := context.WithValue(t.Context(), resolvedCallerKey{}, resolvedCaller{actor: caller})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(decided, http.MethodGet, "/ws/live?web_build=dev", nil))
		return admitted, response
	}
	if admitted, response := upgrade(model.BrowserActor("alice")); !admitted {
		t.Fatalf("alice's own upgrade was answered %d %s, want it admitted", response.Code, response.Body.String())
	}
	admitted, response := upgrade(model.Actor{Kind: "user", ID: "alice"})
	if admitted || response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), apicode.NoIdentity.Name()) {
		t.Fatalf("the upgrade of a caller with no credential: admitted=%t, status=%d body=%s, want 401 %s", admitted, response.Code, response.Body.String(), apicode.NoIdentity.Name())
	}
}

func TestAForeignOriginIsRefused(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	foreign := asUser("alice")
	foreign.Set("Origin", "https://other.example")
	if status := rig.refusedBuild(t, "dev", foreign); status != http.StatusForbidden {
		t.Fatalf("another site's page opening the socket with alice's credential was answered %d, want 403", status)
	}

	own := asUser("alice")
	own.Set("Origin", "http://"+rig.host)
	client := rig.dialBuild(t, "dev", own)
	client.send(t, LiveUnsubscribe{Type: "unsubscribe"})
	client.refusal(t, "", "INVALID_FRAME")
}

func TestABearerMayReadTheSocket(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	seedHubSettings(t, rig.database)
	minted := mintAgentToken(t, rig.handler)
	for name, token := range map[string]string{"the shared token": "agent-token", "a personal token": minted.Token} {
		t.Run(name, func(t *testing.T) {
			client := rig.dial(t, withBearer(token))
			client.send(t, deliverySubscribe("p", presetView(deliveryLiveTimeline, 7, "")))
			client.snapshot(t, "p")
		})
	}
}

// A bearer revoked while its socket is open loses the socket at the next check's resolution, as
// the document socket does: the request's context ends, and the socket closes with 1008. The
// resolutions run on the server's clock (whileCallerResolves), a fake the row moves to each one
// once the socket has armed it, so a resolution comes when the row moves there and at no other
// moment. The socket's read deadline runs on a fake no one moves (liveSocketClock), so no pong the
// runner holds back ends the socket before the revocation. The revoke runs on the socket's own
// server, which drops the token's entry from its identity cache once the revoke commits
// (revokeAgentTokenOf), so the check after it reads the revoked row.
func TestARevokedBearerClosesItsSocketWithPolicyViolation(t *testing.T) {
	t.Parallel()
	resolutions := clocktest.New(time.Now())
	opened := resolutions.Now()
	answer := newPrivacyAnswer(t, resolutions)
	rig := newLiveSocketRig(t, testServerOptions{clock: resolutions, liveSocketClock: clocktest.Held(), privacyAnswer: answer, privacyHubConfigured: true}, nil)
	check := rig.served.deps.CredentialCheck
	minted := mintAgentToken(t, rig.handler)
	requireHeldOpen(t, answer, rig.database)
	client := rig.dial(t, withBearer(minted.Token))

	next := driveHeartbeats(t, resolutions, opened.Add(check), 3, check, 1)
	client.sentNothingUnread(t, "the idle socket of a token that resolves")
	if response := dispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+minted.ID, nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the token: status=%d body=%s", response.Code, response.Body.String())
	}
	resolutions.Set(next)
	if code, _ := client.closeCode(t); code != gws.ClosePolicyViolation {
		t.Fatalf("the revoked token's socket closed with %d, want 1008", code)
	}
	rig.sockets(t, 0)
}

// A page of a newer build may send members this build does not declare while a release rolls
// out: a subscribe frame carrying them is answered with its snapshot. A frame type or a view kind
// this build cannot serve is still refused, so the page reconnects to another process.
func TestASubscribeWithAMemberNoFrameDeclaresIsAnswered(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	seedHubSettings(t, rig.database)
	client := rig.dialBuild(t, "dev", asUser("alice"))

	client.sendText(t, []byte(`{"type":"subscribe","sub":"p","since":1,"view":{"kind":"timeline","window":{"preset":7,"anchor":"end"},"query":"","density":"compact"}}`))
	client.snapshot(t, "p")

	client.sendText(t, []byte(`{"type":"resubscribe","sub":"q"}`))
	client.refusal(t, "q", "INVALID_FRAME")
	client.sendText(t, []byte(`{"type":"subscribe","sub":"r","view":{"kind":"forecast"}}`))
	client.refusal(t, "r", "INVALID_FRAME")
}

func TestAMalformedFrameIsAnErrorFrameNotAClose(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	for _, test := range []struct {
		name   string
		frame  string
		binary bool
		sub    string
		code   string
		names  string
	}{
		{name: "a subscribe without a view", frame: `{"type":"subscribe","sub":"a"}`, sub: "a", code: "INVALID_FRAME"},
		{name: "a subscribe without a sub", frame: `{"type":"subscribe"}`, code: "INVALID_FRAME"},
		{name: "a view of no kind Dispatch serves", frame: `{"type":"subscribe","sub":"b","view":{"kind":"forecast"},"since":1}`, sub: "b", code: "INVALID_FRAME"},
		{name: "an unknown type", frame: `{"type":"resubscribe","sub":"c"}`, sub: "c", code: "INVALID_FRAME"},
		{name: "an unsubscribe without a sub", frame: `{"type":"unsubscribe"}`, code: "INVALID_FRAME"},
		{name: "text that is not JSON", frame: `subscribe`, code: "INVALID_FRAME"},
		{name: "two JSON values", frame: `{"type":"unsubscribe","sub":"d"} {}`, code: "INVALID_FRAME"},
		{name: "a binary message", frame: `{"type":"unsubscribe","sub":"e"}`, binary: true, code: "INVALID_FRAME"},
		{name: "a NUL in the sub", frame: `{"type":"unsubscribe","sub":"f\u0000"}`, code: "NUL_CHARACTER", names: "sub "},
		{name: "a NUL in the query", frame: `{"type":"subscribe","sub":"g","view":{"kind":"timeline","window":{"preset":7},"query":"repo=a%00b"}}`, sub: "g", code: "NUL_CHARACTER", names: "query parameter repo "},
	} {
		kind := gws.TextMessage
		if test.binary {
			kind = gws.BinaryMessage
		}
		if err := client.conn.WriteMessage(kind, []byte(test.frame)); err != nil {
			t.Fatalf("%s: send: %v", test.name, err)
		}
		refusal := client.refusal(t, test.sub, test.code)
		if !strings.HasPrefix(refusal.Message, test.names) || strings.ContainsRune(refusal.Message, 0) {
			t.Fatalf("%s: refusal %q, want one naming %q with no NUL in it", test.name, refusal.Message, test.names)
		}
	}

	client.send(t, deliverySubscribe("h", presetView(deliveryLiveTimeline, 7, "")))
	client.refusal(t, "h", "DELIVERY_NOT_CONFIGURED")
}

func readLimitDeadlines() (deadlines *clocktest.Fake, drain time.Time) {
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	return clocktest.New(start), start.Add(liveSocketCloseWait)
}

func readLimitDrained(t *testing.T, rig *liveSocketRig, deadlines *clocktest.Fake, drain time.Time) {
	t.Helper()
	deadlines.AwaitArmedAt(t, "the deadline of the drain of the rest of the frame past the read limit", drain)
	deadlines.Set(drain)
	rig.sockets(t, 0)
}

func TestAFrameOverTheReadLimitClosesTheSocket(t *testing.T) {
	t.Parallel()
	deadlines, drain := readLimitDeadlines()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: deadlines}, nil)
	dialer := *gws.DefaultDialer
	dialer.WriteBufferSize = 10 << 20
	client := rig.openBuild(t, &dialer, "dev", asUser("alice")).read()

	revisions := strings.Repeat("0", 7<<20)
	subscribe := []byte(`{"type":"subscribe","sub":"r","view":{"kind":"bogus"},"resume":{"seq":"0","revs":{"items":{},"maps":{},"counts":{},"fields":{"f":"` + revisions + `"}}}}`)
	written := make(chan error, 1)
	go func() { written <- client.conn.WriteMessage(gws.TextMessage, subscribe) }()
	if err := testwait.Receive(t, "the write of the 7 MiB subscribe frame", written); err != nil {
		t.Fatalf("write the 7 MiB subscribe frame: %v", err)
	}
	client.refusal(t, "r", "INVALID_FRAME")

	oversized := []byte(`{"type":"unsubscribe","sub":"` + strings.Repeat("a", 9<<20) + `"}`)
	go func() { _ = client.conn.WriteMessage(gws.TextMessage, oversized) }()
	if code, _ := client.closeCode(t); code != gws.CloseMessageTooBig {
		t.Fatalf("a 9 MiB frame closed the socket with %d, want 1009", code)
	}
	readLimitDrained(t, rig, deadlines, drain)
}

// Chrome on desktop sends a message over 64 KiB in frames of at most 131,000 bytes, the capacity of
// the data pipe its renderer fills for the network service (services/network/websocket.cc). The read
// limit counts a message's frames together: the frame that takes the message past 8 MiB closes the
// socket with 1009, though the message never finishes.
func TestAMessageOverTheReadLimitInChromesFramesClosesTheSocket(t *testing.T) {
	t.Parallel()
	deadlines, drain := readLimitDeadlines()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: deadlines}, nil)
	const frame = 131000
	dialer := *gws.DefaultDialer
	dialer.WriteBufferSize = frame
	client := rig.openBuild(t, &dialer, "dev", asUser("alice")).read()

	writer, err := client.conn.NextWriter(gws.TextMessage)
	if err != nil {
		t.Fatalf("open a message: %v", err)
	}
	go func() { _, _ = writer.Write(bytes.Repeat([]byte("a"), 65*frame+1)) }()
	if code, _ := client.closeCode(t); code != gws.CloseMessageTooBig {
		t.Fatalf("65 frames of 131,000 bytes closed the socket with %d, want 1009", code)
	}
	readLimitDrained(t, rig, deadlines, drain)
}

func TestAWindowWiderThanTheMaximumIsAnErrorFrame(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	seedHubSettings(t, rig.database)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	to := time.Now().UTC().Truncate(time.Second)

	client.send(t, deliverySubscribe("wide", timelineRange(to.Add(-maxDeliveryWindow-time.Second), to, "")))
	if refusal := client.refusal(t, "wide", "INVALID_QUERY"); refusal.Message != "from..to must not span more than 84 days" {
		t.Fatalf("refusal %q, want the GET route's", refusal.Message)
	}

	client.send(t, deliverySubscribe("widest", timelineRange(to.Add(-maxDeliveryWindow), to, "")))
	client.snapshot(t, "widest")
}

// The page stops reading, so the server's writer waits in a write on the connection, its queue
// fills, and the next frame overflows it. The writer is held at the gate of heldWrites, as a page
// that reads nothing holds it, rather than by TCP backpressure on shrunken buffers, whose
// wall-clock write deadline this row cannot keep: with
// that deadline dropped instead, one run in about nine stopped with the page's own frames no
// longer reaching the server, so the queue never overflowed. ss showed it on such a run: the page's
// side held 1.2 MB unsent and retransmitted with its timer backed off nine times, while the server
// had received 101 KB and the page knew of 29 KB acknowledged. Two
// product timers would end the held socket on the wall clock before the page reads again on a
// loaded machine, neither of which is this row's subject: the pong deadline, two default
// heartbeats after the open, which runs on a fake no one moves here (liveSocketClock), and the
// write deadline the writer sets on the connection (liveSocketWriteWait), which heldConn moves on
// by the time the write waited at the gate. The heartbeat's ping runs on a fake no one moves too
// (liveSocketPingClock), so no ping and heartbeat frame joins the frames the held writer sends,
// however long the run takes.
func TestASlowReaderIsClosedNotBuffered(t *testing.T) {
	t.Parallel()
	held := &heldWrites{}
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held(), liveSocketPingClock: clocktest.Held()}, held.listen)
	client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice"))
	socket := rig.sockets(t, 1)[0]
	held.hold(t)

	const sent = 300
	sub := strings.Repeat("s", 4096)
	for n := range sent {
		client.sendText(t, []byte(`{"type":"resubscribe","sub":"`+sub+strconv.Itoa(n)+`"}`))
	}
	waitUntil(t, fmt.Sprintf("the socket's %d-frame queue to overflow", liveSocketQueue), socket.overflowed)

	held.release()
	code, messages := client.read().closeCode(t)
	if code != gws.CloseTryAgainLater {
		t.Fatalf("the slow page's socket closed with %d, want 1013", code)
	}
	if messages >= sent {
		t.Fatalf("the slow page was sent %d of %d answers: the socket buffered them", messages, sent)
	}
	rig.sockets(t, 0)
}

func TestShutdownClosesEverySocketWithServiceRestart(t *testing.T) {
	t.Parallel()
	events := newFakeLiveKind(0, 0)
	rig := newLiveSocketRig(t, testServerOptions{liveKinds: map[string]liveKind{liveEventsView: events.kind(true)}}, nil)
	seedHubSettings(t, rig.database)
	person := rig.dialBuild(t, "dev", asUser("alice"))
	agent := rig.dial(t, withBearer("agent-token"))
	person.send(t, deliverySubscribe("t", presetView(deliveryLiveTimeline, 7, "")))
	person.snapshot(t, "t")
	agent.send(t, liveSubscribe("e", eventsView(), ""))
	running := events.next(t, "the agent's events subscription")

	rig.stop()
	for name, client := range map[string]*socketClient{"the person's": person, "the agent's": agent} {
		if code, _ := client.closeCode(t); code != gws.CloseServiceRestart {
			t.Errorf("%s socket closed with %d, want 1012", name, code)
		}
	}
	testwait.Returns(t, "every live socket's handler, and the subscriptions it ran, to return once the server stopped", rig.served.liveSockets.wait)
	testwait.Returns(t, "the delivery hub's generation to return once the server stopped", rig.served.deliveryHub.wait)
	if held := hubConnCount(rig.served.deliveryHub); held != 0 {
		t.Fatalf("the hub holds subscriptions of %d closed sockets", held)
	}
	select {
	case <-running.done:
	default:
		t.Fatal("the socket's wait returned with its events subscription still running")
	}
	if stops := running.stops.Load(); stops != 1 {
		t.Fatalf("the events subscription was stopped %d times, want once", stops)
	}
}

// A socket lives its age on the server's clock (serveLiveSocket), a fake the row moves: short of
// the age the socket still serves, and once the clock reaches it the socket closes with 4001 "max
// age", which a page answers by reopening at once.
func TestASocketPastItsAgeClosesWithMaxAge(t *testing.T) {
	t.Parallel()
	const age = contracts.LiveSocketMinAge
	serverClock := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{clock: serverClock, liveSocketAge: func() time.Duration { return age }}, nil)
	expiry := serverClock.Now().Add(age)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	serverClock.AwaitArmedAt(t, "the socket's age, armed as it opened", expiry)
	sendMarker(t, client)
	if !client.open() {
		t.Fatalf("the socket closed with the server's clock short of its age: %v", client.err)
	}
	rig.sockets(t, 1)
	serverClock.Set(expiry)
	closed := client.closeError(t)
	if closed.Code != contracts.LiveSocketMaxAgeClose || closed.Text != "max age" {
		t.Fatalf("the socket past its age closed with %d %q, want %d \"max age\", which a page answers by reopening at once", closed.Code, closed.Text, contracts.LiveSocketMaxAgeClose)
	}
	rig.sockets(t, 0)
}

func TestEachSocketsAgeFallsInItsWindow(t *testing.T) {
	t.Parallel()
	served := &server{}
	drawn := map[time.Duration]struct{}{}
	for range 1000 {
		age := served.liveSocketAge()
		if age < contracts.LiveSocketMinAge || age >= contracts.LiveSocketMaxAge {
			t.Fatalf("a socket's age %s is outside [%s, %s)", age, contracts.LiveSocketMinAge, contracts.LiveSocketMaxAge)
		}
		drawn[age] = struct{}{}
	}
	if len(drawn) < 990 {
		t.Fatalf("1,000 sockets drew %d distinct ages, want them drawn at random", len(drawn))
	}
}

// An events subscription that keeps the stream queue full while its writer is held neither holds
// back the hub's frames nor overflows the hub's queue: the hub's queue fills beside it, and once
// the writer writes again every hub frame is written ahead of the stream frames still queued.
func TestHubFramesAreWrittenAheadOfAFullStreamQueue(t *testing.T) {
	t.Parallel()
	busy := newFakeLiveKind(-1, 512)
	held := &heldWrites{}
	rig := newLiveSocketRig(t, testServerOptions{
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		liveKinds: map[string]liveKind{liveEventsView: busy.kind(true)},
	}, held.listen)
	recomputes := observeHubRecomputes(rig.served.deliveryHub)
	client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice"))
	held.hold(t)
	client.send(t, liveSubscribe("busy", eventsView(), ""))
	busy.next(t, "the busy events subscription")
	socket := rig.sockets(t, 1)[0]
	held.waitHeld(t, socket)

	const answers = 8
	subs := make([]string, answers)
	for n := range answers {
		subs[n] = "d" + strconv.Itoa(n)
		client.send(t, deliverySubscribe(subs[n], livePipelineView(nil)))
	}
	recomputes.awaitQueued(t, "the hub answers every delivery view", socket, answers)
	if socket.overflowed() {
		t.Fatal("the hub's queue overflowed beside a full stream queue")
	}

	held.release()
	client.read()
	var first LiveError
	for {
		frame := decodeSocketFrame(t, client.take(t, "the first hub frame"))
		if refusal, ok := frame.(LiveError); ok {
			first = refusal
			break
		}
	}
	if first.Code != "DELIVERY_NOT_CONFIGURED" {
		t.Fatalf("the first hub frame = %+v, want DELIVERY_NOT_CONFIGURED", first)
	}
	rest := slices.DeleteFunc(slices.Clone(subs), func(sub string) bool { return sub == first.Sub })
	if len(rest) != answers-1 {
		t.Fatalf("the first hub frame refuses %q, not one of the delivery views %v", first.Sub, subs)
	}
	client.refusals(t, "DELIVERY_NOT_CONFIGURED", rest...)
	client.event(t, "busy")
	if !client.open() {
		t.Fatalf("the socket ended: %v", client.err)
	}
}

// A page that answers each ping keeps its socket, idle, across many heartbeats: each pong moves the
// socket's read deadline two heartbeats past it (serveLiveSocket's pongWait). The pings and the
// read deadline run on one fake of the row's own (liveSocketPingClock, liveSocketClock), which the
// row moves a heartbeat at a time, each time once a pong the page sent after the last move has
// moved the deadline two heartbeats past the clock and the writer has armed its next heartbeat,
// which it does once that heartbeat's ping and frame are written (clock.Ticker): four heartbeats
// on, the socket has been pinged at each, and has outlived the deadline its upgrade armed and the
// one after it, through its pongs alone. A page that answers no ping is the next test's.
func TestPingsKeepAnIdleSocketOpen(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	heartbeats := clocktest.New(start)
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: heartbeats, liveSocketPingClock: heartbeats}, nil)
	heartbeat := defaultStreamHeartbeat
	answering := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice"))
	var pings atomic.Int32
	answering.conn.SetPingHandler(func(data string) error {
		pings.Add(1)
		return answering.conn.WriteControl(gws.PongMessage, []byte(data), time.Time{})
	})
	answering.read()

	heartbeats.AwaitArmedAt(t, "the pong deadline the upgrade armed", start.Add(2*heartbeat))
	heartbeats.AwaitArmedAt(t, "the socket's first heartbeat", start.Add(heartbeat))
	for range 4 {
		heartbeats.Advance(heartbeat)
		heartbeats.AwaitArmedAt(t, "the pong deadline a pong after the move armed", heartbeats.Now().Add(2*heartbeat))
		heartbeats.AwaitArmedAt(t, "the heartbeat after the one the move brought", heartbeats.Now().Add(heartbeat))
	}
	if got := pings.Load(); got != 4 {
		t.Fatalf("the socket sent %d pings over four heartbeats of its clock, want one at each", got)
	}
	if !answering.open() {
		t.Fatalf("an idle page that answers every ping lost its socket after %d pings: %v", pings.Load(), answering.err)
	}
	rig.sockets(t, 1)
}

// A page that answers no ping is closed once two heartbeats pass without a pong. It has gone or
// stopped reading, so the socket sends it no close frame: the connection ends, which a browser
// reports as 1006, and the page reconnects on its backoff, as after every close but 1012, which
// starts the backoff over (packages/dispatch/web/src/api/live-socket.ts, lost). 1008 would say its
// caller no longer resolves. The page reads that end as the end of the stream, which gorilla
// reports as a 1006 no frame carried, or as a reset, which gorilla reports with no code. So the row
// requires each page's read to end on the transport (docspeer.ReadEndedOnTransport), and reads
// whether the server began a close frame off its own writes (servedCloseFrames), which record a frame
// even where a reset after it can keep the frame from the page.
//
// The pings run on a fake of the row's own (liveSocketPingClock) and the read deadlines on another
// (liveSocketClock). The row moves the pings to the first heartbeat, at which every page is pinged
// and answers nothing, reads every socket still open with the read deadlines' clock short of the
// pong deadline each armed as it opened, two heartbeats on, and then moves that clock there.
func TestAPageThatAnswersNoPingLosesItsSocketWithNoCloseFrame(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	pings, deadlines := clocktest.New(start), clocktest.New(start)
	frames := &servedCloseFrames{}
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: deadlines, liveSocketPingClock: pings}, frames.listen)
	heartbeat := defaultStreamHeartbeat
	const silentPages = 8
	silent := make([]*socketClient, silentPages)
	pinged := make([]atomic.Int32, silentPages)
	for i := range silent {
		silent[i] = rig.openBuild(t, gws.DefaultDialer, "dev", asUser("bob"))
		silent[i].conn.SetPingHandler(func(string) error {
			pinged[i].Add(1)
			return nil
		})
		silent[i].read()
	}

	pongDeadline := start.Add(2 * heartbeat)
	deadlines.AwaitArmedCountAt(t, "every socket's pong deadline, armed as it opened", pongDeadline, silentPages)
	pings.AwaitArmedCountAt(t, "every socket's first heartbeat", start.Add(heartbeat), silentPages)
	pings.Set(start.Add(heartbeat))
	pings.AwaitArmedCountAt(t, "every socket's heartbeat after its unanswered ping", start.Add(2*heartbeat), silentPages)
	if open := rig.served.liveSockets.all(); len(open) != silentPages {
		t.Errorf("%d sockets open on the server short of the pong deadline, want every silent page's %d", len(open), silentPages)
	}
	for i, page := range silent {
		if !page.open() {
			t.Errorf("silent page %d's socket ended short of its pong deadline: %v", i, page.err)
		}
	}

	deadlines.Set(pongDeadline)
	for i, page := range silent {
		testwait.Receive(t, fmt.Sprintf("the end of silent page %d's socket, which answers no ping, at its pong deadline", i), page.ended)
		if !docspeer.ReadEndedOnTransport(page.err) {
			t.Errorf("silent page %d's socket did not end in a transport disconnect: its last read: %v", i, page.err)
		}
		if got := pinged[i].Load(); got != 1 {
			t.Errorf("silent page %d was pinged %d times before its socket ended, want the one heartbeat's ping", i, got)
		}
	}
	rig.sockets(t, 0)
	for i := range silent {
		if frames.wroteCloseFrame(i) {
			t.Errorf("the server began to write a close frame on silent page %d's socket, want none: a page that answers no ping loses its socket with no close frame", i)
		}
	}
}

// An idle socket is sent a heartbeat frame beside each ping, since a browser shows the page no
// ping. The heartbeat runs on a fake of the row's own (liveSocketPingClock), which the row moves to
// the first heartbeat once the writer has armed it; the read deadline runs on a fake no one moves
// (liveSocketClock), so the socket waits for its first frame however long the machine takes.
func TestAnIdleDeliverySocketIsSentAHeartbeat(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	pings := clocktest.New(start)
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held(), liveSocketPingClock: pings}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	first := start.Add(defaultStreamHeartbeat)
	pings.AwaitArmedAt(t, "the socket's first heartbeat", first)
	pings.Set(first)
	if data := client.take(t, "the heartbeat"); string(data) != `{"type":"heartbeat"}` {
		t.Fatalf("an idle socket's first frame = %s, want {\"type\":\"heartbeat\"} alone", data)
	}
}

func TestLiveHeartbeatReportsOnlyMatchingPongs(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	pings := clocktest.New(start)
	deadlines := clocktest.New(start)
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: deadlines, liveSocketPingClock: pings}, nil)
	client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice"))
	tags := make(chan string, 1)
	client.conn.SetPingHandler(func(tag string) error {
		tags <- tag
		return nil
	})
	client.read()
	interval := defaultStreamHeartbeat
	tick := func(at time.Time, want string) string {
		t.Helper()
		pings.AwaitArmedAt(t, "the next heartbeat", at)
		pings.Set(at)
		tag := testwait.Receive(t, "the socket's control ping", tags)
		if data := client.take(t, "the heartbeat next to the ping"); string(data) != want {
			t.Fatalf("heartbeat = %s, want %s", data, want)
		}
		return tag
	}
	pong := func(tag string, elapsed time.Duration) {
		t.Helper()
		pings.Advance(elapsed)
		deadlines.Advance(time.Millisecond)
		if err := client.conn.WriteControl(gws.PongMessage, []byte(tag), time.Time{}); err != nil {
			t.Fatal(err)
		}
		deadlines.AwaitArmedAt(t, "the pong renewed the read deadline", deadlines.Now().Add(2*interval))
	}

	const noSample = `{"type":"heartbeat"}`
	const sampled = `{"type":"heartbeat","round_trip_ms":0.125}`
	firstAt := start.Add(interval)
	first := tick(firstAt, noSample)
	pings.AwaitArmedAt(t, "the heartbeat after the first ping", firstAt.Add(interval))
	pong("unsolicited", 50*time.Microsecond)
	pong(first, 75*time.Microsecond)
	secondAt := firstAt.Add(interval)
	second := tick(secondAt, sampled)
	if second == first {
		t.Fatal("the second ping repeated the first ping's payload")
	}
	pings.AwaitArmedAt(t, "the heartbeat after the second ping", secondAt.Add(interval))
	pong(first, time.Millisecond)
	tick(secondAt.Add(interval), sampled)
}
