package shim_test

import (
	"context"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream/transport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// TestTheShimOpensAWorkerStreamOverWSS is the stream of a role in an actor: the shim takes
// wss://<host>:<port>/stream, dials it through the transport the launcher uses, trusts only the CA
// file that LEGION_WORKER_STREAM_CA_FILE names, and starts the agent after the hello.
func TestTheShimOpensAWorkerStreamOverWSS(t *testing.T) {
	t.Parallel()
	accepted := make(chan net.Conn, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != transport.Path {
			http.NotFound(w, r)
			return
		}
		if conn, err := transport.Upgrade(w, r, clock.Real()); err == nil {
			accepted <- conn
		}
	}))
	t.Cleanup(server.Close)
	address := "wss" + strings.TrimPrefix(server.URL, "https") + transport.Path
	network, parsed, err := shim.ParseAddress(address)
	if err != nil || network != "wss" || parsed != address {
		t.Fatalf("ParseAddress(%q) = %q, %q, %v; want wss and the address as given", address, network, parsed, err)
	}
	cfg := config(t, "", newOMP(t))
	cfg.Network, cfg.Address, cfg.StreamCAFile = network, parsed, writeStreamCA(t, server.Certificate().Raw)
	run(t, cfg, newClock())

	conn := testwait.Receive(t, "the shim to open the worker stream over WSS", accepted)
	t.Cleanup(func() { _ = conn.Close() })
	p := &peer{conn: conn, r: shimwire.NewReader(conn), w: shimwire.NewWriter(conn)}
	p.open(t)
}

// TestAWSSStreamWithoutItsCAFileEndsTheShimBeforeItDials shows that a WSS stream without
// LEGION_WORKER_STREAM_CA_FILE is refused at once, as the launcher refuses it, and the shim does not
// retry a dial that cannot succeed.
func TestAWSSStreamWithoutItsCAFileEndsTheShimBeforeItDials(t *testing.T) {
	t.Parallel()
	code, err := shim.Run(context.Background(), shim.Config{
		Network: "wss", Address: "wss://127.0.0.1:1" + transport.Path, BootToken: bootToken, Argv: []string{fakeOMPCopy(t)},
	})
	if code != 1 || err == nil || !strings.Contains(err.Error(), transport.CAFileEnv) {
		t.Fatalf("shim.Run with a WSS stream and no CA file = %d, %v; want 1 and an error that names %s", code, err, transport.CAFileEnv)
	}
}

func writeStreamCA(t *testing.T, der []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "stream-ca.pem")
	if err := os.WriteFile(name, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}
