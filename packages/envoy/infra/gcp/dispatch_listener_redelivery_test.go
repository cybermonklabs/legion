package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// With Dispatch's GitHub App set, the listener runs the webhook redelivery sweep with the same App
// client ID and the same key Secret Dispatch reads, and no hook, so it waits on the gate Dispatch
// opens under the bucket's unprefixed keys. Without the App, the listener renders none of these
// variables. A Dispatch of this release does not sweep itself, so an App with no listener sweep
// would leave failed deliveries unredelivered.
func TestDispatchTurnsOnTheListenersSweepWithItsApp(t *testing.T) {
	t.Parallel()
	sweep := map[string]any{
		"ENVOY_WEBHOOK_REDELIVERY":               "on",
		"ENVOY_WEBHOOK_REDELIVERY_APP_CLIENT_ID": "example-app-client-id",
		"ENVOY_WEBHOOK_REDELIVERY_APP_KEY":       map[string]any{"name": "example-app-key", "key": "private-key.b64"},
	}

	without, _, err := constructDispatch(t, dispatchConstructBaseInputs(), false)
	require.NoError(t, err)
	env := listenerEnv(t, without)
	for name := range sweep {
		require.NotContains(t, env, name)
	}
	require.NotContains(t, env, "ENVOY_WEBHOOK_REDELIVERY_HOOK")

	inputs := dispatchConstructBaseInputs()
	setConstructApp(inputs)
	with, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	env = listenerEnv(t, with)
	for name, value := range sweep {
		require.Equal(t, value, env[name], name)
	}
	require.NotContains(t, env, "ENVOY_WEBHOOK_REDELIVERY_HOOK")
	require.NotContains(t, appEnv(t, with), "DISPATCH_REDELIVERY_HOOK")
}
