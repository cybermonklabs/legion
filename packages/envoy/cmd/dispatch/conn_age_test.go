package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	gws "github.com/gorilla/websocket"
)

// fakeClock is a clock the test moves by hand, so a connection ages without the test sleeping.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// startConnAgeServer serves a 200 handler on the server main runs (newHTTPServer),
// under clock's time.
func startConnAgeServer(t *testing.T, clock *fakeClock) *httptest.Server {
	t.Helper()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHTTPServer(ok, clock.Now)
	server.Start()
	t.Cleanup(server.Close)
	return server
}

// getOnConn sends a GET carrying header and reads its response to the end, so the connection is
// back in the client's pool before it returns. reused says whether the request went out on a
// connection an earlier request had used.
func getOnConn(t *testing.T, client *http.Client, url string, header http.Header) (resp *http.Response, reused bool) {
	t.Helper()
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		req.Header[name] = values
	}
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	return resp, reused
}

func TestMaxConnAgeKeepsAYoungConnection(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	server := startConnAgeServer(t, clock)
	client := server.Client()

	first, reused := getOnConn(t, client, server.URL, nil)
	if reused {
		t.Fatal("first request reused a connection; want a new one")
	}
	if first.Close {
		t.Fatal("response on a new connection carried Connection: close")
	}

	clock.advance(maxConnAge - time.Nanosecond)
	second, reused := getOnConn(t, client, server.URL, nil)
	if !reused {
		t.Fatal("request on a connection younger than maxConnAge opened a new connection")
	}
	if second.Close {
		t.Fatal("response on a connection younger than maxConnAge carried Connection: close")
	}
}

func TestMaxConnAgeClosesAnAgedConnectionAfterItsResponse(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	server := startConnAgeServer(t, clock)
	client := server.Client()

	getOnConn(t, client, server.URL, nil)
	clock.advance(maxConnAge)

	aged, reused := getOnConn(t, client, server.URL, nil)
	if !reused {
		t.Fatal("request after the age opened a new connection; want it on the aged one")
	}
	if !aged.Close {
		t.Fatal("response on a connection maxConnAge old did not carry Connection: close")
	}

	next, reused := getOnConn(t, client, server.URL, nil)
	if reused {
		t.Fatal("request after a Connection: close response reused the aged connection")
	}
	if next.Close {
		t.Fatal("response on the new connection carried Connection: close")
	}
}

func TestMaxConnAgeClosesAnAgedConnectionAfterARejectedUpgrade(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	server := startConnAgeServer(t, clock)
	client := server.Client()

	getOnConn(t, client, server.URL, nil)
	clock.advance(maxConnAge)

	upgrade, reused := getOnConn(t, client, server.URL, http.Header{"Upgrade": {"websocket"}})
	if !reused {
		t.Fatal("upgrade request opened a new connection; want it on the aged one")
	}
	if !upgrade.Close {
		t.Fatal("an aged request whose handler did not upgrade did not carry Connection: close")
	}

	next, reused := getOnConn(t, client, server.URL, nil)
	if reused {
		t.Fatal("request after an aged rejected upgrade reused the connection")
	}
	if next.Close {
		t.Fatal("response on the new connection carried Connection: close")
	}
}

// An aged connection must close after a normal response, but the age header must not reach a
// websocket that takes the connection. ygo's document upgrade (/ws/doc) and /ws/live both upgrade
// this way: the upgrader hijacks before it writes the 101 itself.
func TestMaxConnAgeDoesNotDisturbAnAgedHijackedWebsocket(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	upgraded := make(chan struct{})
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ready" {
			_, _ = io.WriteString(w, "ready")
			return
		}
		socket, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		close(upgraded)
		<-release
		_ = socket.Close()
	})
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHTTPServer(handler, clock.Now)
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	reader := bufio.NewReader(conn)
	send := func(path, headers string) *http.Request {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", path, request.Host, headers); err != nil {
			t.Fatal(err)
		}
		return request
	}

	ready := send("/ready", "")
	response, err := http.ReadResponse(reader, ready)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	clock.advance(maxConnAge)

	handshake := send("/socket", "Connection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n")
	response, err = http.ReadResponse(reader, handshake)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("websocket status = %d, want %d", response.StatusCode, http.StatusSwitchingProtocols)
	}
	if response.Close || strings.EqualFold(response.Header.Get("Connection"), "close") {
		t.Fatalf("hijacked websocket carried Connection: close: %v", response.Header)
	}
	testwait.Receive(t, "the server to hold the websocket after the handshake", upgraded)
}

func TestMaxConnAgeHandlerPassesARequestWithNoAcceptTime(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	handler := maxConnAgeHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), 0, clock.Now)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := recorder.Header().Get("Connection"); got != "" {
		t.Fatalf("Connection = %q on a request with no accept time, want none", got)
	}
}

// TestServerClosesConnectionsAfterShutdownBegins proves that the server main runs
// (newHTTPServer), with the connection age handler in front, leaves shutdown to net/http: once
// Server.Shutdown has begun, a handler still running writes its response with Connection: close
// (keep-alives are off while the server is shutting down), so a draining process sheds every
// connection as its last response goes out, however young the connection.
func TestServerClosesConnectionsAfterShutdownBegins(t *testing.T) {
	t.Parallel()
	shutdownBegun := make(chan struct{})
	entered := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-shutdownBegun
		_, _ = io.WriteString(w, "ok")
	})
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHTTPServer(handler, clock.Now)
	server.Config.RegisterOnShutdown(func() { close(shutdownBegun) })
	server.Start()
	t.Cleanup(server.Close)

	type result struct {
		resp *http.Response
		err  error
	}
	got := make(chan result, 1)
	go func() {
		resp, err := server.Client().Get(server.URL)
		if err == nil {
			_, err = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		got <- result{resp, err}
	}()

	testwait.Receive(t, "the product server (newHTTPServer) to enter the handler", entered)
	ctx := testwait.Context(t)
	shutdown := make(chan error, 1)
	go func() { shutdown <- server.Config.Shutdown(ctx) }()

	r := testwait.Receive(t, "the GET through the product server to answer", got)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if !r.resp.Close {
		t.Fatal("response written after Shutdown began did not carry Connection: close")
	}
	if err := <-shutdown; err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

// loadBalancerBackendKeepalive is how long Google's internal Application Load Balancer keeps an
// idle connection to a backend open, a value Google fixes, and asks of the backend's own idle
// timeout that it be longer ("Backend HTTP keepalive timeout",
// https://docs.cloud.google.com/load-balancing/docs/l7-internal).
const loadBalancerBackendKeepalive = 600 * time.Second

// idleTimeoutOutlastsTheBalancer is nil when server keeps an idle keep-alive connection open longer
// than loadBalancerBackendKeepalive, as net/http reads its idle timeout: IdleTimeout, or ReadTimeout
// where IdleTimeout is zero, and no limit at all where that is zero or negative. Otherwise it says
// what the balancer meets: a server that closes an idle connection first lets the balancer send a
// request on a connection the server has closed, and that request fails with a 502.
func idleTimeoutOutlastsTheBalancer(server *http.Server) error {
	idle := server.IdleTimeout
	if idle == 0 {
		idle = server.ReadTimeout
	}
	if idle > 0 && idle <= loadBalancerBackendKeepalive {
		return fmt.Errorf("the server closes a connection idle for %v, no longer than the %v an internal Application Load Balancer keeps one open, so the balancer can send a request on a connection the server has closed and get a 502", idle, loadBalancerBackendKeepalive)
	}
	return nil
}

// The server main runs (newHTTPServer) keeps an idle connection open past the internal load
// balancer's backend keepalive. The test reads the server's own setting and waits for no idle
// period, so it takes no time and dials nothing.
func TestTheServerKeepsAnIdleConnectionOpenPastTheLoadBalancersBackendKeepalive(t *testing.T) {
	if err := idleTimeoutOutlastsTheBalancer(newHTTPServer(http.NotFoundHandler(), time.Now)); err != nil {
		t.Fatal(err)
	}
}

// The check above fails at the server's old idle timeout of 120 seconds, at the balancer's own 600
// seconds and at a nanosecond, and passes at 601 and 650 seconds, so its failure at a value at or
// below 600 seconds is shown with no edit of the server.
func TestTheIdleCheckFailsAtOrBelowSixHundredSeconds(t *testing.T) {
	for _, row := range []struct {
		idle   time.Duration
		passes bool
	}{
		{120 * time.Second, false},
		{600 * time.Second, false},
		{time.Nanosecond, false},
		{601 * time.Second, true},
		{650 * time.Second, true},
	} {
		err := idleTimeoutOutlastsTheBalancer(&http.Server{IdleTimeout: row.idle})
		if passes := err == nil; passes != row.passes {
			t.Errorf("a server whose IdleTimeout is %v passes the idle check: %t (%v), want %t", row.idle, passes, err, row.passes)
		}
	}
}
