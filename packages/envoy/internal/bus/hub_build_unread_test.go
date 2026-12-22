package bus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

// A connection that reconnects to the same server, whose INFO on the new socket names that server
// but a build that does not decode, reads as unread: a gate made after the reconnect refuses it
// with ErrHubUnread, and does not pass the listed build an earlier socket to that server named.
func TestAReconnectToTheSameServerWhoseINFODoesNotDecodeIsUnread(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	proxy.AnnounceBuild(listed.Version, listed.GitCommit)
	conn, err := Dial(t.Name(), []string{proxy.URL()}, lookupOf(nil), WithReconnectWait(10*time.Millisecond))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	rule := natsversion.HubRule{Minimum: "2.15.5", Patched: []natsversion.HubBuild{listed}}
	gate := func() *HubGate {
		return NewHubGateForTest(t, natsversion.ServiceCatchUp, rule, func() *nats.Conn { return conn })
	}
	require.NoError(t, gate().Serving(testwait.Context(t)), "the gate on the listed build")
	server := conn.ConnectedServerId()

	proxy.AnnounceUnreadableBuild()
	proxy.Cut()
	proxy.Restore()
	testwait.Until(t, "the connection to reconnect", func() (uint64, bool) {
		reconnects := conn.Stats().Reconnects
		return reconnects, reconnects > 0 && conn.IsConnected()
	})
	require.Equal(t, server, conn.ConnectedServerId(), "the reconnect reached another server")
	require.ErrorIs(t, gate().Serving(testwait.Context(t)), natsversion.ErrHubUnread,
		"a gate after the reconnect to the same server, whose new INFO names no build the bus can read")
}
