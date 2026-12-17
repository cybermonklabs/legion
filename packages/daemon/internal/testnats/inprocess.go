package testnats

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/testnatsinprocess"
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
// (testnatsinprocess.Hook), which no release binary can. It links the nats-server the module
// requires, v2.15.1, the version the VM hub runs, or, under forced-order.sh -server 2.15.3, the
// clustered hub's, and is the test's alone, so none of URL's reset, leak check or
// one-test-at-a-time hold applies to it.
func StartInProcess(t testing.TB) (*InProcessServer, string) {
	t.Helper()
	return testnatsinprocess.Start(t)
}

// InProcessURL returns a server from the in-process pool, empty and held for t until t ends.
// It uses URL's reset and leak check, but never reads the external-server variables or starts a
// process. Main shuts down the pool's servers.
func InProcessURL(t testing.TB) string {
	t.Helper()
	return reset(t, &inProcessPool).url
}

// InProcessJetStream returns a JetStream client of a server of the in-process pool, as
// InProcessURL gives it to t.
func InProcessJetStream(t testing.TB) jetstream.JetStream {
	t.Helper()
	conn, js := connect(t, reset(t, &inProcessPool))
	t.Cleanup(conn.Close)
	return js
}

// newInProcessServer starts a pooled server that outlives t. Main runs the shutdown returned by
// StartUnbound; a failed start fails t and tears down what it started.
func newInProcessServer(t testing.TB) *server {
	t.Helper()
	srv, stop := testnatsinprocess.StartUnbound(t)
	return &server{inProcess: srv, stop: stop, url: srv.URL(), monitor: srv.MonitorURL()}
}

// inProcessConnections lists srv's open client connections by id and name from its own Connz,
// which is what its monitoring endpoint answers, read with no HTTP request.
func inProcessConnections(srv *InProcessServer) ([]Connection, error) {
	connz, err := srv.Connz()
	if err != nil {
		return nil, err
	}
	connections := make([]Connection, 0, len(connz.Conns))
	for _, c := range connz.Conns {
		connections = append(connections, Connection{CID: c.Cid, Name: c.Name})
	}
	return connections, nil
}

// StartNkeyAuthorizedInProcess runs a NATS server with JetStream of t's own in this process,
// admitting only the nkey user whose public key is user, shut down when t ends. It returns the
// client URL once the server refuses a client with no credential.
func StartNkeyAuthorizedInProcess(t testing.TB, user string) string {
	t.Helper()
	_, url := StartNkeyAuthorizedUsersInProcess(t, NkeyUser{Public: user})
	return url
}

// StartNkeyAuthorizedUsersInProcess admits users alone, each with its permissions, on a server
// of t's own in this process. The start refuses a server that admits a client with no credential,
// and the leak check runs before shutdown and after the test's clients close. It returns the
// server for a test that reads its log.
func StartNkeyAuthorizedUsersInProcess(t testing.TB, users ...NkeyUser) (*InProcessServer, string) {
	t.Helper()
	srv, url := testnatsinprocess.StartNkeyUsers(t, users...)
	armServerLeakCheck(t, func() ([]Connection, error) { return inProcessConnections(srv) })
	return srv, url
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

// ServerVersion is the version of the nats-server this test binary links and the in-process
// servers run: v2.15.1, as the module requires, or the release
// packages/envoy/scripts/forced-order.sh built the binary against (-server 2.15.3). A test whose
// rows differ by release names each row by it (testnatsinprocess.ServerVersion).
func ServerVersion() string { return testnatsinprocess.ServerVersion() }
