package main

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	gws "github.com/gorilla/websocket"
)

func startConnAgeServer(t *testing.T, clock *clocktest.Fake) *httptest.Server {
	t.Helper()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHTTPServer(ok, nil, httpanswer.Options{Clock: clock})
	server.Start()
	t.Cleanup(server.Close)
	return server
}

func getOnConn(t *testing.T, client *http.Client, url string, header http.Header) (resp *http.Response, reused bool) {
	t.Helper()
	return requestOnConn(t, client, url, header, http.StatusOK)
}

func requestOnConn(t *testing.T, client *http.Client, url string, header http.Header, status int) (resp *http.Response, reused bool) {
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
	if resp.StatusCode != status {
		t.Fatalf("status = %d, want %d", resp.StatusCode, status)
	}
	return resp, reused
}

func TestMaxConnAgeKeepsAYoungConnection(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	server := startConnAgeServer(t, clock)
	client := server.Client()

	first, reused := getOnConn(t, client, server.URL, nil)
	if reused {
		t.Fatal("first request reused a connection; want a new one")
	}
	if first.Close {
		t.Fatal("response on a new connection carried Connection: close")
	}

	clock.Advance(maxConnAge - time.Nanosecond)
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
	clock := clocktest.New(time.Now())
	server := startConnAgeServer(t, clock)
	client := server.Client()

	getOnConn(t, client, server.URL, nil)
	clock.Advance(maxConnAge)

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
	clock := clocktest.New(time.Now())
	server := startConnAgeServer(t, clock)
	client := server.Client()

	getOnConn(t, client, server.URL, nil)
	clock.Advance(maxConnAge)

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

func TestMaxConnAgeClosesAnAgedConnectionAfterARecoveredPanic(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/panic" {
			panic("a handler on an aged connection panicked")
		}
		_, _ = io.WriteString(w, "ok")
	})
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHTTPServer(handler, nil, httpanswer.Options{Clock: clock, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	server.Start()
	t.Cleanup(server.Close)
	client := server.Client()

	getOnConn(t, client, server.URL, nil)
	clock.Advance(maxConnAge)

	recovered, reused := requestOnConn(t, client, server.URL+"/panic", nil, http.StatusInternalServerError)
	if !reused {
		t.Fatal("the panicking request opened a new connection; want it on the aged one")
	}
	if !recovered.Close {
		t.Fatal("the fixed 500 recovered on a connection maxConnAge old did not carry Connection: close")
	}

	next, reused := getOnConn(t, client, server.URL, nil)
	if reused {
		t.Fatal("request after a recovered panic on an aged connection reused it")
	}
	if next.Close {
		t.Fatal("response on the new connection carried Connection: close")
	}
}

func TestMaxConnAgeDoesNotDisturbAnAgedHijackedWebsocket(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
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
	server.Config = newHTTPServer(handler, nil, httpanswer.Options{Clock: clock})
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
	clock.Advance(maxConnAge)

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
	clock := clocktest.New(time.Unix(1_700_000_000, 0))
	handler := maxConnAgeHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), 0, clock.Now)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := recorder.Header().Get("Connection"); got != "" {
		t.Fatalf("Connection = %q on a request with no accept time, want none", got)
	}
}

func TestServerClosesConnectionsAfterShutdownBegins(t *testing.T) {
	t.Parallel()
	shutdownBegun := make(chan struct{})
	entered := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-shutdownBegun
		_, _ = io.WriteString(w, "ok")
	})
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHTTPServer(handler, nil, httpanswer.Options{})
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

const loadBalancerBackendKeepalive = 600 * time.Second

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

// If this test fails because it is brittle, delete it.
func TestTheServerKeepsAnIdleConnectionOpenPastTheLoadBalancersBackendKeepalive(t *testing.T) {
	if err := idleTimeoutOutlastsTheBalancer(newHTTPServer(http.NotFoundHandler(), nil, httpanswer.Options{})); err != nil {
		t.Fatal(err)
	}
}

// If this test fails because it is brittle, delete it.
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
