package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
)

func TestDispatchIsBackAtOnceAfterItsLoginEnds(t *testing.T) {
	t.Parallel()
	for name, options := range map[string]func(func(string) (string, bool)) []envoybustest.ConnectOption{
		"dispatch": func(environment func(string) (string, bool)) []envoybustest.ConnectOption {
			return serverClient(envoybustest.WithEnvironment(environment), envoybustest.WithName("dispatch"))
		},
		"dispatch-ci-backfill":        ciBackfillClient,
		"dispatch-redeliver-webhooks": redeliveryClient,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
			client, err := envoybustest.Connect([]string{hub.URL()}, append(options(hub.Environment), envoybustest.WithReconnectWait(time.Hour))...)
			require.NoError(t, err)
			t.Cleanup(client.Close)
			hub.RequireBackAfterTwoCuts(t, client.Connected)
			require.True(t, hub.Holds(name), "the hub lists the connection under its own name")
		})
	}
	t.Run("agent stream", func(t *testing.T) {
		t.Parallel()
		hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
		conn, err := envoybustest.Dial("dispatch-agent-stream", []string{hub.URL()}, hub.Environment, append(serverBus(), envoybustest.WithReconnectWait(time.Hour))...)
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		hub.RequireBackAfterTwoCuts(t, conn.IsConnected)
	})
	t.Run("outbox", func(t *testing.T) {
		t.Parallel()
		hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
		path, err := dialOutbox([]string{hub.URL()}, hub.Environment, natsgrant.DispatchOutboxInbox("example-dispatch"), nil, envoybustest.WithReconnectWait(time.Hour))
		require.NoError(t, err)
		t.Cleanup(path.Close)
		hub.RequireBackAfterTwoCuts(t, path.Connected)
	})
}
