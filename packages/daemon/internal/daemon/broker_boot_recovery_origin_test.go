package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"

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
	if !d.diagnostics.admitDial() {
		return nil, context.Canceled
	}
	defer d.diagnostics.endDial()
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
