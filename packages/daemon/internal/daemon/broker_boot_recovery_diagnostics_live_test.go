//go:build e2e

// The parts of the transport recorder (broker_boot_recovery_diagnostics_test.go) that only the
// broker boot recovery driver calls: its call traces, its dial cancellation and its final account.

package daemon

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync/atomic"
	"syscall"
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
