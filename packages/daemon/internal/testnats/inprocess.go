package testnats

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testnatsinprocess"
	"github.com/nats-io/nats.go/jetstream"
)

type InProcessServer = testnatsinprocess.Server

func StartInProcess(t testing.TB) (*InProcessServer, string) {
	t.Helper()
	return testnatsinprocess.Start(t)
}

func InProcessURL(t testing.TB) string {
	t.Helper()
	return reset(t, &inProcessPool).url
}

func InProcessJetStream(t testing.TB) jetstream.JetStream {
	t.Helper()
	conn, js := connect(t, reset(t, &inProcessPool))
	t.Cleanup(conn.Close)
	return js
}

func newInProcessServer(t testing.TB) *server {
	t.Helper()
	srv, stop := testnatsinprocess.StartUnbound(t)
	return &server{inProcess: srv, stop: stop, url: srv.URL(), monitor: srv.MonitorURL()}
}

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

func StartNkeyAuthorizedInProcess(t testing.TB, user string) string {
	t.Helper()
	_, url := StartNkeyAuthorizedUsersInProcess(t, NkeyUser{Public: user})
	return url
}

func StartNkeyAuthorizedUsersInProcess(t testing.TB, users ...NkeyUser) (*InProcessServer, string) {
	t.Helper()
	srv, url := testnatsinprocess.StartNkeyUsers(t, users...)
	armServerLeakCheck(t, func() ([]Connection, error) { return inProcessConnections(srv) })
	return srv, url
}

func StartAnnouncing(t testing.TB, version string) (*InProcessServer, string) {
	t.Helper()
	return testnatsinprocess.StartAnnouncing(t, version)
}

func ServerVersion() string { return testnatsinprocess.ServerVersion() }
