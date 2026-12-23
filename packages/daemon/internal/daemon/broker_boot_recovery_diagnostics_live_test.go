//go:build e2e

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

type bootDiagnosticRequestIDKey struct{}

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

func (d *bootDiagnostics) cancelOrphanDials() {
	d.mu.Lock()
	d.canceling = true
	transports := slices.Clone(d.transports)
	d.mu.Unlock()
	for _, transport := range transports {
		transport.CloseIdleConnections()
	}
}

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

func (d *bootDiagnostics) drainFailed() {
	d.mu.Lock()
	d.integrity.DrainErrors++
	d.mu.Unlock()
}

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

type bootDiagnosticCallKey struct{}

type bootDiagnosticCall struct {
	requestID       int64
	caller, process string
	returned        *atomic.Bool
}

func bootTCPPort(address net.Addr) int {
	if tcp, ok := address.(*net.TCPAddr); ok && tcp != nil && tcp.Port > 0 && tcp.Port <= 65535 {
		return tcp.Port
	}
	return 0
}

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
