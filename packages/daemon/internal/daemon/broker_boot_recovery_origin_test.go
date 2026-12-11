package daemon

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// bootSidecarDialer changes only the TCP destination. The request URL, TLS name and headers
// continue to name the origin, and a refused connection consumes its turn without a retry.
type bootSidecarDialer struct {
	origin      string
	sidecars    []string
	next        atomic.Int64
	diagnostics *bootDiagnostics
}

func (d *bootSidecarDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	diagnostics := d.diagnostics
	diagnostics.mu.Lock()
	if diagnostics.canceling {
		diagnostics.mu.Unlock()
		return nil, context.Canceled
	}
	diagnostics.activeDials++
	diagnostics.mu.Unlock()
	defer func() {
		diagnostics.mu.Lock()
		diagnostics.activeDials--
		diagnostics.connectionChangedLocked()
		diagnostics.mu.Unlock()
	}()
	if address != d.origin || len(d.sidecars) == 0 {
		err := errors.New("sidecar dial does not name the configured origin or has no sidecars")
		call, _ := ctx.Value(bootDiagnosticCallKey{}).(bootDiagnosticCall)
		d.diagnostics.record(bootDiagnostic{Component: "transport", Operation: "dial", Side: "harness",
			Direction: "caller-to-sidecar", RequestID: call.requestID, Caller: call.caller, Process: call.process}, err)
		return nil, err
	}
	n := d.next.Add(1) - 1
	index := int(n % int64(len(d.sidecars)))
	return d.diagnostics.dialSidecar(ctx, network, d.sidecars[index], index, n+1)
}

// bootOriginGuard keeps the origin's port bound, but no measured caller should reach it.
// Each accepted connection is evidence that a caller bypassed the direct sidecar dialer.
type bootOriginGuard struct {
	front       net.Listener
	diagnostics *bootDiagnostics
	closing     atomic.Bool
	closeOnce   sync.Once
	drained     chan struct{}
}

func newBootOriginGuard(front net.Listener, diagnostics *bootDiagnostics) *bootOriginGuard {
	g := &bootOriginGuard{front: front, diagnostics: diagnostics, drained: make(chan struct{})}
	go func() {
		defer close(g.drained)
		g.accept()
	}()
	return g
}

func (g *bootOriginGuard) accept() {
	for {
		connection, err := g.front.Accept()
		if err != nil {
			intentional := g.closing.Load() && errors.Is(err, net.ErrClosed)
			g.diagnostics.record(bootDiagnostic{Component: "origin-guard", Operation: "accept", Side: "harness",
				Direction: "caller-to-origin", Intentional: intentional}, err)
			if !intentional {
				g.diagnostics.drainFailed()
			}
			return
		}
		g.diagnostics.bypassed()
		g.diagnostics.record(bootDiagnostic{Component: "origin-guard", Operation: "bypass", Side: "harness",
			Direction: "caller-to-origin", RemoteTCPPort: bootTCPPort(connection.RemoteAddr())}, nil)
		_ = connection.Close()
	}
}

func (g *bootOriginGuard) closeAndWait(ctx context.Context) bool {
	g.closeOnce.Do(func() {
		g.closing.Store(true)
		if err := g.front.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			g.diagnostics.drainFailed()
		}
	})
	select {
	case <-g.drained:
		return true
	case <-ctx.Done():
		g.diagnostics.drainFailed()
		return false
	}
}

func bootTestOriginGuard(t *testing.T, diagnostics *bootDiagnostics) *bootOriginGuard {
	t.Helper()
	front, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	guard := newBootOriginGuard(front, diagnostics)
	t.Cleanup(func() {
		if !guard.closeAndWait(testwait.Context(t)) {
			t.Error("the origin guard did not drain")
		}
	})
	return guard
}

func bootReadDiagnostics(t *testing.T, output []byte) []bootDiagnostic {
	t.Helper()
	var events []bootDiagnostic
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var event bootDiagnostic
		if err := decoder.Decode(&event); err == io.EOF {
			return events
		} else if err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
}

func TestBootSidecarDialerAlternatesWithoutChangingTheOrigin(t *testing.T) {
	t.Parallel()
	type received struct {
		sidecar         int
		host, forwarded string
	}
	arrived := make(chan received, 4)
	var sidecars []string
	roots := x509.NewCertPool()
	for index := range 2 {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			arrived <- received{sidecar: index, host: r.Host, forwarded: r.Header.Get("X-Forwarded-For")}
			w.WriteHeader(http.StatusOK)
		}))
		server.StartTLS()
		defer server.Close()
		roots.AddCert(server.Certificate())
		sidecars = append(sidecars, server.Listener.Addr().String())
	}
	var output bytes.Buffer
	d := newBootDiagnostics(&output, "candidate", "all")
	guard := bootTestOriginGuard(t, d)
	origin := guard.front.Addr().String()
	dialer := &bootSidecarDialer{origin: origin, sidecars: sidecars, diagnostics: d}
	transport := &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DialContext: dialer.DialContext}
	d.registerTransport(transport)
	defer transport.CloseIdleConnections()
	var ports [4]int
	for n := range 4 {
		var trace bootCallTrace
		var returned atomic.Bool
		ctx := context.WithValue(testwait.Context(t), bootDiagnosticCallKey{}, bootDiagnosticCall{
			requestID: int64(n + 1), caller: "fixture", process: "fixture-process", returned: &returned})
		request, err := http.NewRequestWithContext(trace.withContext(ctx), http.MethodGet, "https://"+origin+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Forwarded-For", "198.18.0.7")
		response, err := transport.RoundTrip(request)
		returned.Store(true)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || trace.stage() != "" {
			t.Fatalf("request %d: status %d, stage %q", n+1, response.StatusCode, trace.stage())
		}
		ports[n] = trace.usedLocalTCPPort()
		got := testwait.Receive(t, "the sidecar's unchanged request headers", arrived)
		if got.sidecar != n%2 || got.host != origin || got.forwarded != "198.18.0.7" {
			t.Fatalf("request %d reached %+v, origin %s", n+1, got, origin)
		}
	}
	transport.CloseIdleConnections()
	if !d.waitConnections(testwait.Context(t)) || !guard.closeAndWait(testwait.Context(t)) {
		t.Fatal("the direct sidecar connections or origin guard did not drain")
	}
	account := d.finish(true)
	if !account.complete() || account.Bypassed != 0 || account.OpenConns != 0 || account.LateDials != 0 {
		t.Fatalf("direct dial accounting = %+v", account)
	}
	mappings := 0
	for _, event := range bootReadDiagnostics(t, output.Bytes()) {
		if event.Operation != "dial-connected" {
			continue
		}
		n := mappings
		if n >= 4 || event.RequestID != int64(n+1) || event.ConnectionID != int64(n+1) || event.Sidecar == nil || *event.Sidecar != n%2 ||
			event.Caller != "fixture" || event.Process != "fixture-process" || event.LocalTCPPort == 0 || event.LocalTCPPort != ports[n] ||
			event.RemoteTCPPort == 0 || event.ConnectSeconds == nil || *event.ConnectSeconds < 0 {
			t.Fatalf("request-to-connection mapping %d = %+v, used ports %v", n+1, event, ports)
		}
		mappings++
	}
	if mappings != 4 || dialer.next.Load() != 4 {
		t.Fatalf("got %d mappings and %d dials, want four of each", mappings, dialer.next.Load())
	}
}

func TestBootSidecarDialerRefusalConsumesOneTurn(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	var output bytes.Buffer
	d := newBootDiagnostics(&output, "candidate", "all")
	guard := bootTestOriginGuard(t, d)
	origin := guard.front.Addr().String()
	dialer := &bootSidecarDialer{origin: origin, sidecars: []string{testport.Refused(t), server.Listener.Addr().String()}, diagnostics: d}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: dialer.DialContext,
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	d.registerTransport(transport)
	defer transport.CloseIdleConnections()
	for n := range 2 {
		var trace bootCallTrace
		ctx := context.WithValue(testwait.Context(t), bootDiagnosticCallKey{}, bootDiagnosticCall{requestID: int64(n + 1)})
		request, err := http.NewRequestWithContext(trace.withContext(ctx), http.MethodGet, "https://"+origin, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := transport.RoundTrip(request)
		if n == 0 {
			if !errors.Is(err, syscall.ECONNREFUSED) || trace.stage() != "connect" || trace.usedLocalTCPPort() != 0 || dialer.next.Load() != 1 {
				t.Fatalf("first call: error %v, stage %s, local port %d, dials %d", err, trace.stage(), trace.usedLocalTCPPort(), dialer.next.Load())
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("healthy sidecar returned %d", response.StatusCode)
			}
		}
	}
	transport.CloseIdleConnections()
	if !d.waitConnections(testwait.Context(t)) || !guard.closeAndWait(testwait.Context(t)) {
		t.Fatal("the sidecar transport or guard did not drain")
	}
	if account := d.finish(true); !account.complete() {
		t.Fatalf("refusal accounting = %+v", account)
	}
	events := bootReadDiagnostics(t, output.Bytes())
	if len(events) != 3 || events[0].Operation != "dial" || events[0].Error == nil || events[0].Error.Class != "refused" ||
		len(events[0].Error.Errnos) != 1 || events[0].Error.Errnos[0] != int(syscall.ECONNREFUSED) || events[0].Side != "sidecar" ||
		events[0].Sidecar == nil || *events[0].Sidecar != 0 || events[0].ConnectionID != 1 || events[0].RequestID != 1 ||
		events[0].ConnectSeconds == nil || events[1].Operation != "dial-connected" || events[1].Sidecar == nil || *events[1].Sidecar != 1 ||
		events[1].ConnectionID != 2 || events[1].RequestID != 2 || dialer.next.Load() != 2 {
		t.Fatalf("refusal or alternation evidence = %+v, dials %d", events, dialer.next.Load())
	}
}

func TestBootSidecarDialerAttributesTCPPeerTLSAlert(t *testing.T) {
	t.Parallel()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a client without a certificate reached the HTTP handler")
	}))
	server.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13}
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	d := newBootDiagnostics(io.Discard, "candidate", "all")
	guard := bootTestOriginGuard(t, d)
	origin := guard.front.Addr().String()
	dialer := &bootSidecarDialer{origin: origin, sidecars: []string{server.Listener.Addr().String()}, diagnostics: d}
	ctx := testwait.Context(t)
	connection, err := dialer.DialContext(ctx, "tcp", origin)
	if err != nil {
		t.Fatal(err)
	}
	client := tls.Client(connection, &tls.Config{RootCAs: roots, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13})
	defer client.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.HandshakeContext(ctx); err != nil {
		t.Fatal(err)
	}
	// TLS 1.3 completes the client's handshake before the server checks its absent
	// certificate. The first read receives the server's actual TCP TLS alert.
	var body [1]byte
	_, err = client.Read(body[:])
	var operation *net.OpError
	if !errors.As(err, &operation) || operation.Op != "remote error" {
		t.Fatalf("first TLS read = %v, want a received peer alert", err)
	}
	facts := bootDescribeError(err)
	if side := bootDiagnosticErrorSide(ctx, err, "caller"); side != "sidecar" || facts.Class != "tls" {
		t.Fatalf("peer alert: side %s, facts %+v, want sidecar and unchanged tls class", side, facts)
	}
	t.Logf("real TCP peer alert: side=sidecar class=%s", facts.Class)
	for _, nonPeer := range []error{
		&net.OpError{Op: "local error", Err: operation.Err},
		&net.OpError{Op: "remote error", Err: errors.New("tls: a peer alert in text only")},
	} {
		if side := bootDiagnosticErrorSide(ctx, nonPeer, "caller"); side != "unknown" {
			t.Errorf("a local alert or non-TLS remote error was charged to %s", side)
		}
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if !d.waitConnections(testwait.Context(t)) || !guard.closeAndWait(testwait.Context(t)) {
		t.Fatal("the TLS connection or origin guard did not drain")
	}
	if account := d.finish(true); !account.complete() || dialer.next.Load() != 1 {
		t.Fatalf("peer-alert accounting = %+v, dials %d", account, dialer.next.Load())
	}
}

func TestBootSidecarDialerRejectsOtherOrigins(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	d := newBootDiagnostics(&output, "candidate", "all")
	dialer := &bootSidecarDialer{origin: "127.0.0.1:8443", sidecars: []string{testport.Refused(t)}, diagnostics: d}
	ctx := context.WithValue(testwait.Context(t), bootDiagnosticCallKey{}, bootDiagnosticCall{requestID: 7, caller: "fixture"})
	connection, err := dialer.DialContext(ctx, "tcp", "credential-sentinel.invalid:1234")
	if err == nil || connection != nil || dialer.next.Load() != 0 {
		t.Fatalf("an unexpected origin was dialed: connection %v, error %v, dials %d", connection, err, dialer.next.Load())
	}
	d.finish(true)
	events := bootReadDiagnostics(t, output.Bytes())
	if len(events) != 1 || events[0].Operation != "dial" || events[0].Side != "harness" || events[0].RequestID != 7 ||
		strings.Contains(output.String(), "credential-sentinel") {
		t.Fatalf("unexpected-origin evidence = %s", output.String())
	}
}

func TestBootDiagnosticsClosesAdmissionBeforeDelayedTransportDial(t *testing.T) {
	t.Parallel()
	sink := &bootHeldDiagnosticSink{entered: make(chan struct{}), release: make(chan struct{})}
	close(sink.release)
	d := newBootDiagnostics(sink, "candidate", "all")
	guard := bootTestOriginGuard(t, d)
	origin := guard.front.Addr().String()
	dialer := &bootSidecarDialer{origin: origin, sidecars: []string{testport.Refused(t)}, diagnostics: d}
	var underlyingDials atomic.Int64
	d.dialer.ControlContext = func(context.Context, string, string, syscall.RawConn) error {
		underlyingDials.Add(1)
		return nil
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	type dialResult struct {
		connection net.Conn
		err        error
	}
	dialed := make(chan dialResult, 1)
	transport := &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			close(entered)
			<-release
			connection, err := dialer.DialContext(ctx, network, address)
			dialed <- dialResult{connection, err}
			return connection, err
		}}
	d.registerTransport(transport)
	defer d.cancelOrphanDials()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	var returned atomic.Bool
	ctx = context.WithValue(ctx, bootDiagnosticCallKey{}, bootDiagnosticCall{
		requestID: 7, caller: "fixture", process: "fixture-process", returned: &returned})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+origin, nil)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		response, err := transport.RoundTrip(request)
		returned.Store(true)
		if response != nil {
			_ = response.Body.Close()
		}
		result <- err
	}()
	testwait.Receive(t, "the transport callback held before diagnostic admission", entered)
	cancel()
	if err := testwait.Receive(t, "the canceled request to return before dial admission", result); !errors.Is(err, context.Canceled) || !returned.Load() {
		t.Fatalf("held callback request: error %v, returned %v", err, returned.Load())
	}
	d.cancelOrphanDials()
	if !d.waitConnections(testwait.Context(t)) || !guard.closeAndWait(testwait.Context(t)) {
		t.Fatal("the unadmitted dial or origin guard did not drain")
	}
	if sink.calls.Load() != 0 {
		t.Fatal("a network callback invoked the diagnostic sink before the flush")
	}
	d.finish(true)
	account := d.finalAccount(nil)
	if !account.complete() || account.ActiveDials != 0 || account.OpenConns != 0 || account.LateDials != 0 {
		t.Fatalf("unadmitted dial accounting = %+v", account)
	}
	persisted, sinkCalls := sink.output.String(), sink.calls.Load()
	releaseOnce.Do(func() { close(release) })
	late := testwait.Receive(t, "the delayed callback rejected after the final account", dialed)
	if late.connection != nil {
		_ = late.connection.Close()
	}
	if late.connection != nil || !errors.Is(late.err, context.Canceled) {
		t.Fatalf("delayed callback: connection %v, error %v", late.connection, late.err)
	}
	for _, attempt := range []struct {
		name    string
		dialer  *bootSidecarDialer
		address string
	}{
		{"configured origin", dialer, origin},
		{"wrong origin", dialer, "credential-sentinel.invalid:1234"},
		{"no sidecars", &bootSidecarDialer{origin: origin, diagnostics: d}, origin},
	} {
		connection, err := attempt.dialer.DialContext(testwait.Context(t), "tcp", attempt.address)
		if connection != nil {
			_ = connection.Close()
		}
		if connection != nil || !errors.Is(err, context.Canceled) || attempt.dialer.next.Load() != 0 {
			t.Fatalf("%s after closure: connection %v, error %v, turns %d", attempt.name, connection, err, attempt.dialer.next.Load())
		}
	}
	if underlyingDials.Load() != 0 || dialer.next.Load() != 0 {
		t.Fatalf("closed admission started %d underlying dials and consumed %d turns", underlyingDials.Load(), dialer.next.Load())
	}
	if after := d.finalAccount(nil); after != account || !after.complete() || after.LostLines != 0 || after.LateLines != 0 {
		t.Fatalf("callbacks changed the final account: before %+v, after %+v", account, after)
	}
	if sink.calls.Load() != sinkCalls || sink.output.String() != persisted {
		t.Fatal("a callback invoked or changed the diagnostic sink after the final account")
	}
}

func TestBootDiagnosticsOwnsLateSidecarDials(t *testing.T) {
	t.Parallel()
	for _, cancelDial := range []bool{true, false} {
		name := "connect late"
		if cancelDial {
			name = "cancel orphan"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
			defer server.Close()
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			var output bytes.Buffer
			d := newBootDiagnostics(&output, "candidate", "all")
			guard := bootTestOriginGuard(t, d)
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			d.dialer.ControlContext = func(ctx context.Context, _, _ string, _ syscall.RawConn) error {
				close(entered)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-release:
					return nil
				}
			}
			origin := guard.front.Addr().String()
			dialer := &bootSidecarDialer{origin: origin, sidecars: []string{server.Listener.Addr().String()}, diagnostics: d}
			transport := &http.Transport{DisableKeepAlives: true, DialContext: dialer.DialContext,
				TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
			d.registerTransport(transport)
			defer d.cancelOrphanDials()
			// The short deadline is the behavior under test, not a cleanup or observation bound.
			ctx, cancel := context.WithTimeout(testwait.Context(t), 100*time.Millisecond)
			defer cancel()
			var returned atomic.Bool
			ctx = context.WithValue(ctx, bootDiagnosticCallKey{}, bootDiagnosticCall{
				requestID: 7, caller: "fixture", process: "fixture-process", returned: &returned})
			var trace bootCallTrace
			request, err := http.NewRequestWithContext(trace.withContext(ctx), http.MethodGet, "https://"+origin, nil)
			if err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			go func() {
				response, err := transport.RoundTrip(request)
				returned.Store(true)
				if response != nil {
					_ = response.Body.Close()
				}
				result <- err
			}()
			testwait.Receive(t, "the held TCP dial to start", entered)
			if err := testwait.Receive(t, "the request's own deadline", result); !errors.Is(err, context.DeadlineExceeded) || trace.stage() != "connect" {
				t.Fatalf("held dial request: error %v, stage %q", err, trace.stage())
			}
			if account := d.finalAccount(nil); account.ActiveDials != 1 || account.OpenConns != 0 {
				t.Fatalf("the returned request lost its active dial: %+v", account)
			}
			if cancelDial {
				d.cancelOrphanDials()
				d.cancelOrphanDials()
			} else {
				releaseOnce.Do(func() { close(release) })
			}
			if !d.waitConnections(testwait.Context(t)) || !guard.closeAndWait(testwait.Context(t)) {
				t.Fatal("the late dial or its unused connection did not drain")
			}
			account := d.finish(true)
			if !account.complete() || account.ActiveDials != 0 || account.OpenConns != 0 || account.LateDials != 1 {
				t.Fatalf("late dial accounting = %+v", account)
			}
			events := bootReadDiagnostics(t, output.Bytes())
			if len(events) != 2 {
				t.Fatalf("late dial events = %+v", events)
			}
			event := events[0]
			if !event.Late || event.RequestID != 7 || event.Caller != "fixture" || event.Process != "fixture-process" ||
				event.Sidecar == nil || *event.Sidecar != 0 || event.ConnectionID != 1 || event.ConnectSeconds == nil {
				t.Fatalf("late dial lost its call: %+v", event)
			}
			if cancelDial {
				if event.Operation != "dial" || event.Error == nil || event.Error.Class != "canceled" || !event.Intentional ||
					!event.CleanupRequested || event.Side != "harness" {
					t.Fatalf("orphan cancellation evidence = %+v", event)
				}
			} else if event.Operation != "dial-connected" || event.Error != nil || event.Intentional || event.CleanupRequested ||
				event.LocalTCPPort == 0 || event.RemoteTCPPort == 0 {
				t.Fatalf("late connection evidence = %+v", event)
			}
		})
	}
}

func TestBootCallTraceStagesAndLateHooks(t *testing.T) {
	t.Parallel()
	var trace bootCallTrace
	hooks := httptrace.ContextClientTrace(trace.withContext(context.Background()))
	if trace.stage() != "connect" {
		t.Fatal("a fresh trace is not connecting")
	}
	hooks.ConnectDone("tcp", "ignored", syscall.ECONNREFUSED)
	if trace.stage() != "connect" {
		t.Fatal("a refused TCP dial advanced the trace")
	}
	hooks.ConnectDone("tcp", "ignored", nil)
	hooks.TLSHandshakeDone(tls.ConnectionState{}, io.EOF)
	if trace.stage() != "tls" {
		t.Fatal("a failed handshake advanced the trace")
	}
	hooks.TLSHandshakeDone(tls.ConnectionState{}, nil)
	hooks.WroteRequest(httptrace.WroteRequestInfo{Err: io.ErrClosedPipe})
	if trace.stage() != "request" {
		t.Fatal("a failed write advanced the trace")
	}
	hooks.WroteRequest(httptrace.WroteRequestInfo{})
	if trace.stage() != "response" {
		t.Fatal("a written request is not waiting for a response")
	}
	hooks.GotFirstResponseByte()
	// Hooks from a dial that outlives its request may arrive after the caller reads stage.
	var work sync.WaitGroup
	for range 4 {
		work.Go(func() {
			for range 64 {
				hooks.ConnectDone("tcp", "ignored", nil)
				hooks.TLSHandshakeDone(tls.ConnectionState{}, nil)
				hooks.WroteRequest(httptrace.WroteRequestInfo{})
				_ = trace.stage()
				_ = trace.usedLocalTCPPort()
			}
		})
	}
	work.Wait()
	if trace.stage() != "" {
		t.Fatal("late hooks changed a trace that received its first response byte")
	}
}
