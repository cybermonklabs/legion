//go:build unix

package natscallout

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
)

// cutoffConnzQuery is the page of a hub server's monitoring port selection-ttl-cutoff.sh reads
// first, each later page asked at another offset.
const cutoffConnzQuery = "/connz?auth=true&state=open&offset=0&limit=1024"

// cutoffConnection is the part of one connection of /connz?auth=true that selection-ttl-cutoff.sh
// reads: its id, its client name, the user the server authorized it as and when it opened.
type cutoffConnection struct {
	CID            uint64    `json:"cid"`
	Name           string    `json:"name"`
	AuthorizedUser string    `json:"authorized_user"`
	Start          time.Time `json:"start"`
}

// selection-ttl-cutoff.sh classes each connection of a hub server by the user /connz?auth=true
// reports it under, its authorized_user, so this pins that field on a real nats-server, the version
// the tests link and TestTheTestsRunTheClusteredHubsServerVersion holds to the clustered hub's
// (2.15.3): a connection the auth service admitted is reported under the name of the user the
// service answered, the decision's <kind>/<machine id or account> (listener/example-hub here), and
// a static nkey user of the configuration under its public nkey, which the read maps to its
// auth.conf user. Each is listed with the client name it sent and the time it opened, the two other
// fields the read judges. So the read uses authorized_user, not name_tag: nats-server fills
// name_tag from the account's tag, not the user's.
//
// It fails when the server reports the callout's user under another field or as another name: an
// answer that names no user (callout.go's user.Name) leaves the connection under the user its
// CONNECT sent, `service`.
func TestTheHubReportsTheCalloutsUserAsTheConnectionsAuthorizedUser(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	staticSeed, staticKey := testnats.User(t)
	server, url := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{NKey: staticKey, Publish: []string{"_INBOX.>"}, Subscribe: []string{"_INBOX.>"}})
	deps := Deps{ServiceToken: serviceTokens(writerTokens(time.Now())), Metrics: NewMetrics(metrics.New())}
	startService(t, url, keys, deps, Decide)

	before := time.Now()
	listener, err := nats.Connect(url, nats.Name(markedName), nats.UserInfo(natscred.ServiceUser, "listener-token"),
		nats.Timeout(10*time.Second), nats.NoReconnect())
	require.NoError(t, err, "the hub refused the listener")
	t.Cleanup(listener.Close)
	const staticName = "a static user's client"
	static, err := nats.Connect(url, nats.Name(staticName), testnats.SeedOption(t, staticSeed), nats.Timeout(10*time.Second), nats.NoReconnect())
	require.NoError(t, err, "the hub refused its static user")
	t.Cleanup(static.Close)

	response, err := http.Get(server.MonitorURL() + cutoffConnzQuery)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	require.Equal(t, http.StatusOK, response.StatusCode, "the hub's %s", cutoffConnzQuery)
	var connz struct {
		Connections []cutoffConnection `json:"connections"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&connz))
	listed := map[string]cutoffConnection{}
	for _, conn := range connz.Connections {
		listed[conn.Name] = conn
	}
	t.Logf("nats-server %s listed %+v", natsserver.VERSION, connz.Connections)

	for _, want := range []struct {
		name, user string
	}{
		{markedName, string(config.NATSListener) + "/example-hub"},
		{staticName, staticKey},
	} {
		conn, ok := listed[want.name]
		require.True(t, ok, "the hub's %s lists no connection named %q", cutoffConnzQuery, want.name)
		require.Equal(t, want.user, conn.AuthorizedUser, "the authorized_user of the connection named %q", want.name)
		require.False(t, conn.Start.Before(before.Add(-time.Second)), "the connection named %q opened at %s, before the test connected it", want.name, conn.Start)
	}
}
