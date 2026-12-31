//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type LiveSocketRig struct {
	Handler  http.Handler
	Database *store.Store
	Served   *api.ServerForTest
	Host     string
	Url      string
	Stop     context.CancelFunc
}

func NewLiveSocketRig(t *testing.T, options TestServerOptions, listen func(net.Listener) net.Listener) *LiveSocketRig {
	t.Helper()
	lifetime, stop := context.WithCancel(t.Context())
	options.Lifetime = lifetime
	handler, database, _, served := NewRegisteredTestServer(t, options)
	httpServer := httptest.NewUnstartedServer(handler)
	if listen != nil {
		httpServer.Listener = listen(httpServer.Listener)
	}
	httpServer.Start()
	testcleanup.Add(t, httpServer.Close)
	host := strings.TrimPrefix(httpServer.URL, "http://")
	return &LiveSocketRig{Handler: handler, Database: database, Served: served, Host: host, Url: "ws://" + host + "/ws/live", Stop: stop}
}

func (rig *LiveSocketRig) HubOnClock(fake *clocktest.Fake) *HubRig {
	clock := &FakeHubClock{On: fake, Fake: fake}
	hub := &HubRig{
		Handler: rig.Handler, Database: rig.Database, Deps: (*api.ServerDepsForTest(rig.Served)),
		Hub: api.ServerDeliveryHubForTest(rig.Served), Relay: (*api.ServerEventRelayForTest(rig.Served)),
		hubStore: api.ServerDepsForTest(rig.Served).Store, Clock: clock,
	}
	(*core.DeliveryHubClockForTest(hub.Hub)) = clock
	hub.observeHub()
	return hub
}

func DeliverySubscribe(sub string, view core.DeliveryLiveView) access.LiveSubscribe {
	return access.LiveSubscribe{Type: "subscribe", Sub: sub, View: core.LiveView{DeliveryLiveView: view}}
}

func (rig *LiveSocketRig) Sockets(t *testing.T, n int) []*core.LiveSocketForTest {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d live sockets open on the server", n), func() ([]*core.LiveSocketForTest, bool) {
		open := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served))
		return open, len(open) == n
	})
}

type SocketClient struct {
	Conn     *gws.Conn
	Frames   chan []byte
	Ended    chan struct{}
	Err      error
	database *store.Store
}

func NewSocketClient(conn *gws.Conn) *SocketClient {
	return &SocketClient{Conn: conn, Frames: make(chan []byte, 4096), Ended: make(chan struct{})}
}

func (rig *LiveSocketRig) Open(t *testing.T, dialer *gws.Dialer, header http.Header) *SocketClient {
	t.Helper()
	return OpenLiveSocketAt(t, dialer, rig.Url, header).ServedBy(rig.Database)
}

func (rig *LiveSocketRig) OpenBuild(t *testing.T, dialer *gws.Dialer, build string, header http.Header) *SocketClient {
	t.Helper()
	return OpenLiveSocketAt(t, dialer, LiveSocketOfBuild(rig, build), header).ServedBy(rig.Database)
}

func OpenLiveSocketAt(t *testing.T, dialer *gws.Dialer, url string, header http.Header) *SocketClient {
	t.Helper()
	conn, response, err := apitest.DialLive(t, dialer, url, header)
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open %s: %v (%s)", url, err, status)
	}
	testcleanup.Add(t, func() { _ = conn.Close() })
	return NewSocketClient(conn)
}

func (rig *LiveSocketRig) Dial(t *testing.T, header http.Header) *SocketClient {
	t.Helper()
	return rig.Open(t, gws.DefaultDialer, header).Read()
}

func (rig *LiveSocketRig) DialBuild(t *testing.T, build string, header http.Header) *SocketClient {
	t.Helper()
	return rig.OpenBuild(t, gws.DefaultDialer, build, header).Read()
}

func (rig *LiveSocketRig) Refused(t *testing.T, header http.Header) int {
	t.Helper()
	return rig.RefusedBuild(t, "", header)
}

func (rig *LiveSocketRig) RefusedBuild(t *testing.T, build string, header http.Header) int {
	t.Helper()
	conn, response, err := apitest.DialLive(t, gws.DefaultDialer, LiveSocketOfBuild(rig, build), header)
	if err == nil {
		_ = conn.Close()
		t.Fatal("the upgrade succeeded; want it refused")
	}
	if response == nil {
		t.Fatalf("dial: %v, with no response", err)
	}
	return response.StatusCode
}

func (c *SocketClient) Read() *SocketClient {
	go func() {
		defer close(c.Ended)
		for {
			kind, data, err := c.Conn.ReadMessage()
			if err != nil {
				c.Err = err
				return
			}
			if kind != gws.TextMessage {
				c.Err = fmt.Errorf("a message of kind %d", kind)
				return
			}
			c.Frames <- data
		}
	}()
	return c
}

func (c *SocketClient) Send(t *testing.T, frame any) {
	t.Helper()
	data, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode %T: %v", frame, err)
	}
	c.SendText(t, data)
}

func (c *SocketClient) SendText(t *testing.T, data []byte) {
	t.Helper()
	if err := c.Conn.WriteMessage(gws.TextMessage, data); err != nil {
		t.Fatalf("send %.120s: %v", data, err)
	}
}

func (c *SocketClient) Take(t *testing.T, what string) []byte {
	t.Helper()
	arrived := testwait.Receive(t, what, c.arrivalOf(true))
	if arrived.Ended {
		t.Fatalf("the socket ended (%v) waiting for %s", arrived.Err, what)
	}
	return arrived.Data
}

func (c *SocketClient) Next(t *testing.T, what string) any {
	t.Helper()
	for {
		frame := DecodeSocketFrame(t, c.Take(t, what))
		if _, beat := frame.(core.LiveHeartbeat); !beat {
			return frame
		}
	}
}

func (c *SocketClient) Arrival() <-chan apitest.SocketArrival { return c.arrivalOf(false) }

func (c *SocketClient) arrivalOf(heartbeats bool) <-chan apitest.SocketArrival {
	arrived := make(chan apitest.SocketArrival, 1)
	deliver := func(data []byte) bool {
		var head struct {
			Type string `json:"type"`
		}
		if !heartbeats && json.Unmarshal(data, &head) == nil && head.Type == "heartbeat" {
			return false
		}
		arrived <- apitest.SocketArrival{Data: data}
		return true
	}
	go func() {
		for {
			select {
			case data := <-c.Frames:
				if deliver(data) {
					return
				}
			case <-c.Ended:
				for {
					select {
					case data := <-c.Frames:
						if deliver(data) {
							return
						}
					default:
						arrived <- apitest.SocketArrival{Ended: true, Err: c.Err}
						return
					}
				}
			}
		}
	}()
	return arrived
}

func (c *SocketClient) Snapshot(t *testing.T, sub string) core.DeliveryLiveSnapshot {
	t.Helper()
	frame := c.Next(t, "the snapshot of "+sub)
	snapshot, ok := frame.(core.DeliveryLiveSnapshot)
	if !ok || snapshot.Sub != sub {
		t.Fatalf("frame = %+v, want the snapshot of %s", frame, sub)
	}
	return snapshot
}

func (c *SocketClient) Delta(t *testing.T, sub string) core.DeliveryLiveDelta {
	t.Helper()
	frame := c.Next(t, "a delta of "+sub)
	delta, ok := frame.(core.DeliveryLiveDelta)
	if !ok || delta.Sub != sub {
		t.Fatalf("frame = %+v, want a delta of %s", frame, sub)
	}
	return delta
}

func (c *SocketClient) Refusal(t *testing.T, sub, code string) dispatchwire.LiveError {
	t.Helper()
	frame := c.Next(t, code+" for "+strconv.Quote(sub))
	refusal, ok := frame.(dispatchwire.LiveError)
	if !ok || refusal.Sub != sub || refusal.Code != code {
		t.Fatalf("frame = %+v, want %s for %q", frame, code, sub)
	}
	return refusal
}

func (c *SocketClient) Refusals(t *testing.T, code string, subs ...string) {
	t.Helper()
	waiting := make(map[string]bool, len(subs))
	for _, sub := range subs {
		waiting[sub] = true
	}
	for len(waiting) > 0 {
		switch frame := DecodeSocketFrame(t, c.Take(t, code+" for each of "+strings.Join(subs, ", "))).(type) {
		case core.LiveHeartbeat:
		case dispatchwire.LiveError:
			if frame.Code != code || !waiting[frame.Sub] {
				t.Fatalf("frame = %+v, want %s for one of %v not yet refused", frame, code, subs)
			}
			delete(waiting, frame.Sub)
		default:
			t.Fatalf("frame = %+v, want %s for one of %v", frame, code, subs)
		}
	}
}

func (c *SocketClient) Event(t *testing.T, sub string) core.LiveEventFrame {
	t.Helper()
	frame := c.Next(t, "an event of "+sub)
	event, ok := frame.(core.LiveEventFrame)
	if !ok || event.Sub != sub {
		t.Fatalf("frame = %+v, want an event of %s", frame, sub)
	}
	return event
}

func (c *SocketClient) Quiet(t *testing.T, within time.Duration, why, what string) {
	t.Helper()
	testwait.Span(t, within, why)
	c.SentNothingUnread(t, what)
}

func (c *SocketClient) SentNothingUnread(t *testing.T, what string) {
	t.Helper()
	for {
		select {
		case data := <-c.Frames:
			if _, beat := DecodeSocketFrame(t, data).(core.LiveHeartbeat); !beat {
				t.Fatalf("%s: the socket sent %.200s", what, data)
			}
		default:
			if !c.Open() {
				t.Fatalf("%s: the socket ended (%v)", what, c.Err)
			}
			return
		}
	}
}

func (c *SocketClient) CloseError(t *testing.T) *gws.CloseError {
	t.Helper()
	c.awaitEnd(t)
	var closed *gws.CloseError
	if !errors.As(c.Err, &closed) {
		t.Fatalf("the socket ended with %v, which carries no close code", c.Err)
	}
	return closed
}

func (c *SocketClient) CloseCode(t *testing.T) (code, messages int) {
	t.Helper()
	messages = c.awaitEnd(t)
	var closed *gws.CloseError
	if errors.As(c.Err, &closed) {
		return closed.Code, messages
	}
	t.Logf("the socket ended with an error that carries no close code: %v", c.Err)
	return 0, messages
}

func (c *SocketClient) awaitEnd(t *testing.T) int {
	t.Helper()
	messages := 0
	return testwait.Until(t, "the socket's end (messages taken so far)", func() (int, bool) {
		for {
			select {
			case <-c.Frames:
				messages++
			case <-c.Ended:
				return messages + len(c.Frames), true
			default:
				return messages, false
			}
		}
	})
}

func (c *SocketClient) Open() bool {
	select {
	case <-c.Ended:
		return false
	default:
		return true
	}
}

func DecodeSocketFrame(t *testing.T, data []byte) any {
	t.Helper()
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		t.Fatalf("a frame that is not a JSON object: %.200s: %v", data, err)
	}
	switch head.Type {
	case "snapshot":
		return apitest.DecodeSocketFrameAs[core.DeliveryLiveSnapshot](t, data)
	case "delta":
		return apitest.DecodeSocketFrameAs[core.DeliveryLiveDelta](t, data)
	case "freshness":
		return apitest.DecodeSocketFrameAs[core.DeliveryLiveFreshness](t, data)
	case "error":
		return apitest.DecodeSocketFrameAs[dispatchwire.LiveError](t, data)
	case "heartbeat":
		return apitest.DecodeSocketFrameAs[core.LiveHeartbeat](t, data)
	case "events_start":
		return apitest.DecodeSocketFrameAs[access.LiveEventsStart](t, data)
	case "event":
		return apitest.DecodeSocketFrameAs[core.LiveEventFrame](t, data)
	case "agent":
		return apitest.DecodeSocketFrameAs[core.LiveAgentFrame](t, data)
	case "ended":
		return apitest.DecodeSocketFrameAs[access.LiveEnded](t, data)
	}
	t.Fatalf("a frame of no known type: %.200s", data)
	return nil
}

type HeldWrites struct {
	mu      sync.Mutex
	gate    chan struct{}
	Waiting atomic.Int32
}

func (held *HeldWrites) Listen(listener net.Listener) net.Listener {
	return heldListener{Listener: listener, held: held}
}

func (held *HeldWrites) Hold(t *testing.T) {
	t.Helper()
	held.mu.Lock()
	defer held.mu.Unlock()
	if held.gate == nil {
		held.gate = make(chan struct{})
	}
	testcleanup.Add(t, held.Release)
}

func (held *HeldWrites) Release() {
	held.mu.Lock()
	defer held.mu.Unlock()
	if held.gate != nil {
		close(held.gate)
		held.gate = nil
	}
}

func (held *HeldWrites) WaitHeld(t *testing.T, socket *core.LiveSocketForTest) {
	t.Helper()
	apitest.WaitUntil(t, "the writer held with the stream queue full", func() bool {
		return held.Waiting.Load() > 0 && streamFull(socket)
	})
}

func (held *HeldWrites) Current() chan struct{} {
	held.mu.Lock()
	defer held.mu.Unlock()
	return held.gate
}

type heldListener struct {
	net.Listener
	held *HeldWrites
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
	held     *HeldWrites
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
	if gate := c.held.Current(); gate != nil {
		reached := time.Now()
		c.held.Waiting.Add(1)
		<-gate
		c.held.Waiting.Add(-1)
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

func streamFull(socket *core.LiveSocketForTest) bool {
	return cap((*core.LiveSocketStreamForTest(socket))) > 0 && len((*core.LiveSocketStreamForTest(socket))) == cap((*core.LiveSocketStreamForTest(socket)))
}
