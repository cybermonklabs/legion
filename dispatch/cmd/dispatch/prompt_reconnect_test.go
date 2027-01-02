package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

func TestDispatchIsBackAtOnceAfterItsLoginEnds(t *testing.T) {
	t.Parallel()
	for name, options := range map[string]func(func(string) (string, bool)) ([]envoybustest.ConnectOption, error){
		"dispatch": func(environment func(string) (string, bool)) ([]envoybustest.ConnectOption, error) {
			return serverClient("dispatch", environment, natscred.EnvironmentCredential(environment))
		},
		"dispatch-ci-backfill": func(environment func(string) (string, bool)) ([]envoybustest.ConnectOption, error) {
			return ciBackfillClient(environment), nil
		},
		"dispatch-redeliver-webhooks": func(environment func(string) (string, bool)) ([]envoybustest.ConnectOption, error) {
			return redeliveryClient(environment), nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
			connect, err := options(hub.Environment)
			require.NoError(t, err)
			client, err := envoybustest.Connect([]string{hub.URL()}, append(connect, envoybustest.WithReconnectWait(time.Hour), envoybustest.WithLogger(envoybustest.Logger(t)))...)
			require.NoError(t, err)
			t.Cleanup(client.Close)
			hub.RequireBackAfterTwoCuts(t, name, client.Connected)
		})
	}
	t.Run("agent stream", func(t *testing.T) {
		t.Parallel()
		hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
		conn, err := dialAgentStream("dispatch-agent-stream", []string{hub.URL()}, hub.Environment, natscred.EnvironmentCredential(hub.Environment), envoybustest.WithReconnectWait(time.Hour), envoybustest.WithLogger(envoybustest.Logger(t)))
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		hub.RequireBackAfterTwoCuts(t, "dispatch-agent-stream", conn.IsConnected)
	})
	t.Run("outbox", func(t *testing.T) {
		t.Parallel()
		hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
		path, err := dialOutbox([]string{hub.URL()}, hub.Environment, natscred.EnvironmentCredential(hub.Environment), natsgrant.DispatchOutboxInbox("example-dispatch"), unobserved, envoybustest.WithReconnectWait(time.Hour), envoybustest.WithLogger(envoybustest.Logger(t)))
		require.NoError(t, err)
		t.Cleanup(path.Close)
		hub.RequireBackAfterTwoCuts(t, "dispatch-outbox", path.Connected)
	})
}
