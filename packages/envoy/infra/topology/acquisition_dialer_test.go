//go:build unix

package topology

import (
	"context"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTopologyAcquisitionDetachesFromOtherServerReconnect(t *testing.T) {
	t.Parallel()
	_, server := testnats.Start(t)
	first := testnats.StartProxy(t, server)
	second := testnats.StartProxy(t, server)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	conn, err := connect(ctx, strings.Join([]string{first.URL(), second.URL()}, ","), "",
		func(context.Context, bool) (string, error) { return "", nil },
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}), false)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	connected := conn.ConnectedUrlRedacted()
	cancel()
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
	if connected == first.URL() {
		first.Cut()
	} else {
		require.Equal(t, second.URL(), connected)
		second.Cut()
	}
	testwait.Eventually(t, "the admitted connection to reconnect to its other server", func() bool {
		return conn.IsConnected() && conn.ConnectedUrlRedacted() != connected
	})
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
}
