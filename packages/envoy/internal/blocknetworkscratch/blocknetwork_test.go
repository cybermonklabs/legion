// Package blocknetworkscratch is c-block-network's scratch proof for public PR #7470, in a
// temporary commit of that pull request that a later forward commit deletes: a test target that
// owns its server reaches it on loopback and reaches no other host under linux-sandbox's
// block-network, and the same test in a target without the tag reaches api.github.com. Each
// target names its tests with -test.run and what the dial to api.github.com must do with
// BLOCK_NETWORK_SCRATCH_OUTSIDE.
package blocknetworkscratch

import (
	"context"
	"net"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
)

// requireLoopback fails t unless host is an address of the loopback network (127.0.0.0/8, ::1).
func requireLoopback(t *testing.T, what, host string) {
	t.Helper()
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		t.Fatalf("%s answers on %q, not on a loopback address", what, host)
	}
	t.Logf("%s answers on %s, a loopback address", what, host)
}

// TestItsOwnNATSAnswersOnLoopback starts a NATS server in the test process, connects to it on the
// loopback address its URL names and makes one round trip.
func TestItsOwnNATSAnswersOnLoopback(t *testing.T) {
	_, address := testnats.Start(t)
	parsed, err := url.Parse(address)
	if err != nil {
		t.Fatalf("parse the server's URL %q: %v", address, err)
	}
	requireLoopback(t, "the target's NATS server", parsed.Hostname())
	conn, err := nats.Connect(address, nats.Name(t.Name()))
	if err != nil {
		t.Fatalf("connect to the target's NATS server: %v", err)
	}
	defer conn.Close()
	rtt, err := conn.RTT()
	if err != nil {
		t.Fatalf("a round trip to the target's NATS server: %v", err)
	}
	t.Logf("a round trip to the target's NATS server took %s", rtt)
}

// TestItsOwnPostgresAnswersOnLoopback connects to the server the target's service started
// (LEGION_TEST_PG_DSN, which bazel/go/defs.bzl's postgres service gives the test) on its loopback
// address and reads its version.
func TestItsOwnPostgresAnswersOnLoopback(t *testing.T) {
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Fatal("LEGION_TEST_PG_DSN is unset: the target starts no postgres service")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse LEGION_TEST_PG_DSN: %v", err)
	}
	requireLoopback(t, "the target's PostgreSQL server", config.Host)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to the target's PostgreSQL server: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var version string
	if err := conn.QueryRow(ctx, "select version()").Scan(&version); err != nil {
		t.Fatalf("read the target's PostgreSQL server's version: %v", err)
	}
	t.Logf("the target's PostgreSQL server: %s", version)
}

// TestTheNetworkBeyondLoopback dials api.github.com:443: a target tagged block-network must fail
// to (BLOCK_NETWORK_SCRATCH_OUTSIDE=refused), and the same test in a target without the tag must
// open the connection (reached).
func TestTheNetworkBeyondLoopback(t *testing.T) {
	want := os.Getenv("BLOCK_NETWORK_SCRATCH_OUTSIDE")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", "api.github.com:443")
	if err == nil {
		_ = conn.Close()
	}
	switch want {
	case "refused":
		if err == nil {
			t.Fatal("a target tagged block-network opened a connection to api.github.com:443")
		}
		t.Logf("api.github.com:443 is out of reach under block-network: %v", err)
	case "reached":
		if err != nil {
			t.Fatalf("a target without block-network could not reach api.github.com:443: %v", err)
		}
		t.Log("a target without block-network reached api.github.com:443")
	default:
		t.Fatalf("BLOCK_NETWORK_SCRATCH_OUTSIDE is %q; the target names refused or reached", want)
	}
}
