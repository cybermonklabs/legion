package testnats

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testnatsinprocess"
)

// InProcessServer is a nats-server running inside the test process (Envoy's
// internal/testnats.Server, through packages/envoy/testnatsinprocess): its URL stays the same
// across a Stop and a Start, and a restart keeps its JetStream store, as a server restarted on its
// own volume does.
type InProcessServer = testnatsinprocess.Server

// StartInProcess runs a nats-server with JetStream of t's own inside the test process, shut down
// and its store removed when t ends, and returns it with its client URL. It is the server a
// forced-order test of the daemon holds: packages/envoy/scripts/forced-order.sh -C packages/daemon
// builds the test binary with a nats-server that carries the hold points
// (testnatsinprocess.Hook). It links the nats-server the module requires, v2.15.1, the version the
// VM hub runs, or, under forced-order.sh -server 2.15.3, the clustered hub's, as every server of
// this package does, and is the test's alone, so none of URL's reset, leak check or
// one-test-at-a-time hold applies to it.
func StartInProcess(t testing.TB) (*InProcessServer, string) {
	t.Helper()
	return testnatsinprocess.Start(t)
}

// StartAnnouncing runs a nats-server with JetStream and no users of t's own inside the test
// process, as StartInProcess does, whose clients read version as the server's own: its relay
// writes version into every INFO the server sends them (testnatsinprocess.StartAnnouncing). It is
// for a test whose subject is only the version a server reports, such as one the daemon refuses
// (natsversion.Refusal of nats-server 2.10.29): the server is the linked v2.15.1 and serves
// everything else as that release does. A test whose subject is how another release behaves runs
// in a target of packages/envoy/scripts/forced-order.sh, built against that release. The server is
// the test's alone, as StartInProcess's is.
func StartAnnouncing(t testing.TB, version string) (*InProcessServer, string) {
	t.Helper()
	return testnatsinprocess.StartAnnouncing(t, version)
}

// ServerVersion is the version of the nats-server this test binary links, which every server of
// this package runs: v2.15.1, as the module requires, or the release
// packages/envoy/scripts/forced-order.sh built the binary against (-server 2.15.3). A test whose
// rows differ by release names each row by it (testnatsinprocess.ServerVersion).
func ServerVersion() string { return testnatsinprocess.ServerVersion() }
