package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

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
