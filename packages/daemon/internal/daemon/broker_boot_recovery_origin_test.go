package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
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
