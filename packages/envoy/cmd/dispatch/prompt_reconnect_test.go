package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/testnatscallout"
)

func TestDispatchIsBackAtOnceAfterItsLoginEnds(t *testing.T) {
	t.Parallel()
	t.Run("client", func(t *testing.T) {
		t.Parallel()
		hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
		client, err := bus.Connect([]string{hub.URL()}, serverClient(bus.WithEnvironment(hub.Environment), bus.WithName("dispatch"), bus.WithReconnectWait(time.Hour))...)
		require.NoError(t, err)
		t.Cleanup(client.Close)
		hub.RequireBackAfterTwoCuts(t, client.Connected)
	})
	t.Run("agent stream", func(t *testing.T) {
		t.Parallel()
		hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
		conn, err := bus.Dial("dispatch-agent-stream", []string{hub.URL()}, hub.Environment, append(serverBus(), bus.WithReconnectWait(time.Hour))...)
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		hub.RequireBackAfterTwoCuts(t, conn.IsConnected)
	})
}
