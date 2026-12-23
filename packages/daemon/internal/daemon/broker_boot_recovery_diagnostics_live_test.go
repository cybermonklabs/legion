//go:build e2e

// The parts of the transport recorder (broker_boot_recovery_diagnostics_test.go) that only the
// broker boot recovery driver calls: its call traces, its sidecar dials, its dial cancellation
// and its final account.

package daemon

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Only the proxy's own Rewrite installs this holder; no incoming header supplies its value.
type bootDiagnosticRequestIDKey struct{}

// waitConnections runs after caller roots stop and cancelOrphanDials closes dial admission and
// cancels abandoned transport work. Counts own each admitted callback through its final capture
// and each connection through Close. Only closed admission makes zero counts prove quiescence;
// closing the origin guard alone cannot stop a direct sidecar dial.
func (d *bootDiagnostics) waitConnections(ctx context.Context) bool {
	for {
		d.mu.Lock()
		if d.activeDials == 0 && d.openConns == 0 {
			d.mu.Unlock()
			return true
		}
		if d.connectionChanged == nil {
			d.connectionChanged = make(chan struct{})
		}
		changed := d.connectionChanged
		d.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			d.drainFailed()
			return false
		}
	}
}

func (d *bootDiagnostics) registerTransport(transport *http.Transport) {
	d.mu.Lock()
	d.transports = append(d.transports, transport)
	canceling := d.canceling
	d.mu.Unlock()
	if canceling {
		transport.CloseIdleConnections()
	}
}

// cancelOrphanDials closes callback admission under the counting mutex before ending transport
// dials whose request has already stopped waiting. Transport retains the dial's context after
// RoundTrip returns, including while TLS is still in progress.
func (d *bootDiagnostics) cancelOrphanDials() {
	d.mu.Lock()
	d.canceling = true
	transports := slices.Clone(d.transports)
	d.mu.Unlock()
	for _, transport := range transports {
		transport.CloseIdleConnections()
	}
}

// admitDial counts a dial callback unless cancelOrphanDials has closed admission. An admitted
// callback calls endDial once, after its final capture.
func (d *bootDiagnostics) admitDial() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.canceling {
		return false
	}
	d.activeDials++
	return true
}

func (d *bootDiagnostics) endDial() {
	d.mu.Lock()
	d.activeDials--
	d.connectionChangedLocked()
	d.mu.Unlock()
}

func (d *bootDiagnostics) connectionChangedLocked() {
	if d.connectionChanged != nil {
		close(d.connectionChanged)
		d.connectionChanged = nil
	}
}

func (d *bootDiagnostics) bypassed() {
	d.mu.Lock()
	d.integrity.Bypassed++
	d.mu.Unlock()
}

// drainFailed counts a cleanup join that did not finish, or a component that closed with an
// error. It never touches the sink, and the account stays incomplete.
func (d *bootDiagnostics) drainFailed() {
	d.mu.Lock()
	d.integrity.DrainErrors++
	d.mu.Unlock()
}

// finalAccount is the account taken after the sink is closed, so it holds a close failure, any
// capture lost after finish and the dials and connections still active now. The account finish
// returns is taken before that close and is not the final one.
func (d *bootDiagnostics) finalAccount(closeError error) bootDiagnosticIntegrity {
	d.mu.Lock()
	defer d.mu.Unlock()
	if closeError != nil {
		d.integrity.WriteErrors++
	}
	account := d.integrity
	account.ActiveDials = d.activeDials
	account.OpenConns = d.openConns
	return account
}

// Hooks can outlive RoundTrip. They keep only atomic state, never a request or its payload.
type bootCallTrace struct {
	connected, handshaken, written, firstByte atomic.Bool
	localTCPPort                              atomic.Int64
}

func (c *bootCallTrace) withContext(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		ConnectDone: func(_, _ string, err error) {
			if err == nil {
				c.connected.Store(true)
			}
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil {
				c.handshaken.Store(true)
			}
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				c.written.Store(true)
			}
		},
		GotFirstResponseByte: func() { c.firstByte.Store(true) },
		GotConn: func(info httptrace.GotConnInfo) {
			c.localTCPPort.Store(int64(bootTCPPort(info.Conn.LocalAddr())))
		},
	})
}

func (c *bootCallTrace) stage() string {
	switch {
	case c.firstByte.Load():
		return ""
	case c.written.Load():
		return "response"
	case c.handshaken.Load():
		return "request"
	case c.connected.Load():
		return "tls"
	default:
		return "connect"
	}
}

func (c *bootCallTrace) usedLocalTCPPort() int { return int(c.localTCPPort.Load()) }

// bootDiagnosticContext is the state of a request's own context once its call failed.
func bootDiagnosticContext(ctx context.Context) string {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "deadline"
	case errors.Is(ctx.Err(), context.Canceled):
		return "canceled"
	default:
		return "active"
	}
}

func bootDiagnosticErrorSide(ctx context.Context, err error, caller string) string {
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return caller
	}
	facts := bootDescribeError(err)
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		facts.peerTLSAlert || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "sidecar"
	}
	for _, operation := range facts.NetOps {
		if (operation.Operation == "read" || operation.Operation == "write") &&
			(operation.Network == "tcp" || operation.Network == "tcp4" || operation.Network == "tcp6") {
			return "sidecar"
		}
	}
	return "unknown"
}

// bootDiagnosticCallKey carries locally generated metadata for every outgoing call. Unlike the
// proxy's mutable request-ID holder, these values stay with a dial after its request has returned.
type bootDiagnosticCallKey struct{}

type bootDiagnosticCall struct {
	requestID       int64
	caller, process string
	returned        *atomic.Bool
}

// bootTCPPort reads only the numeric TCP port; zero or an unavailable port is not a measurement.
func bootTCPPort(address net.Addr) int {
	if tcp, ok := address.(*net.TCPAddr); ok && tcp != nil && tcp.Port > 0 && tcp.Port <= 65535 {
		return tcp.Port
	}
	return 0
}

// dialSidecar runs only within an admitted bootSidecarDialer.DialContext callback. It preserves
// Transport's nil-hook fallback: an unconfigured net.Dialer, not http.DefaultTransport's defaults.
// Its TCP connection stays counted through Close, including TLS handshakes and connections
// Transport opens after their request has already returned.
func (d *bootDiagnostics) dialSidecar(ctx context.Context, network, address string, sidecar int, connectionID int64) (net.Conn, error) {
	call, _ := ctx.Value(bootDiagnosticCallKey{}).(bootDiagnosticCall)
	start := time.Now()
	connection, err := d.dialer.DialContext(ctx, network, address)
	seconds := time.Since(start).Seconds()
	late := call.returned != nil && call.returned.Load()
	d.mu.Lock()
	intentional := d.canceling && errors.Is(err, context.Canceled)
	if late {
		d.integrity.LateDials++
	}
	if err == nil {
		d.openConns++
	}
	d.mu.Unlock()
	event := bootDiagnostic{Component: "transport", Operation: "dial", Side: bootTCPDialSide(err),
		Direction: "caller-to-sidecar", RequestID: call.requestID, Caller: call.caller, Process: call.process,
		Sidecar: &sidecar, ConnectionID: connectionID, ConnectSeconds: &seconds, Late: late,
		Intentional: intentional, CleanupRequested: intentional}
	if err != nil {
		if intentional {
			event.Side = "harness"
		}
		d.record(event, err)
		return connection, err
	}
	event.Operation, event.Side = "dial-connected", "unknown"
	event.LocalTCPPort, event.RemoteTCPPort = bootTCPPort(connection.LocalAddr()), bootTCPPort(connection.RemoteAddr())
	d.record(event, nil)
	return &bootDiagnosticConn{Conn: connection, diagnostics: d}, nil
}

type bootDiagnosticConn struct {
	net.Conn
	diagnostics *bootDiagnostics
	once        sync.Once
	err         error
}

func (c *bootDiagnosticConn) Close() error {
	c.once.Do(func() {
		c.err = c.Conn.Close()
		c.diagnostics.mu.Lock()
		c.diagnostics.openConns--
		c.diagnostics.connectionChangedLocked()
		c.diagnostics.mu.Unlock()
	})
	return c.err
}

func bootTCPDialSide(err error) string {
	switch {
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.ECONNABORTED):
		return "sidecar"
	case errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE),
		errors.Is(err, syscall.ENOBUFS), errors.Is(err, syscall.ENOMEM), errors.Is(err, syscall.EADDRNOTAVAIL):
		return "harness"
	default:
		return "unknown"
	}
}
