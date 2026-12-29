package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

func TestDispatchIsBackAtOnceAfterItsLoginEnds(t *testing.T) {
	t.Parallel()
	for name, options := range map[string]func(func(string) (string, bool)) []bus.ConnectOption{
		"client": func(environment func(string) (string, bool)) []bus.ConnectOption {
			return serverClient(bus.WithEnvironment(environment), bus.WithName("dispatch"))
		},
		"ci-backfill": ciBackfillClient,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
			client, err := bus.Connect([]string{hub.URL()}, append(options(hub.Environment), bus.WithReconnectWait(time.Hour))...)
			require.NoError(t, err)
			t.Cleanup(client.Close)
			hub.RequireBackAfterTwoCuts(t, client.Connected)
		})
	}
	t.Run("agent stream", func(t *testing.T) {
		t.Parallel()
		hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
		conn, err := bus.Dial("dispatch-agent-stream", []string{hub.URL()}, hub.Environment, append(serverBus(), bus.WithReconnectWait(time.Hour))...)
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		hub.RequireBackAfterTwoCuts(t, conn.IsConnected)
	})
}
