package gcp_test

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
)

func setListenerAsksServiceEnds(a *gcp.DispatchArgs) {
	a.AgentSecretsUrl, a.AgentSecretsAudience = "https://example-broker.internal.example/", "example-broker-audience"
	a.ListenerAsksServiceEnds = true
}

func TestDispatchListenerAsksItsBrokerAboutServiceEnds(t *testing.T) {
	t.Parallel()
	const listener = "example-dispatch-listener"
	render := func(edit func(*gcp.DispatchArgs)) (env, volumes map[string]any, mounts []any, callers []string) {
		m, err := runDispatch(t, dispatchArgsWith(edit)(), true)
		require.NoError(t, err)
		template := deploymentPodTemplate(t, m, listener)
		container := podContainer(t, template, "envoy-listener")
		return containerEnv(t, container), podVolumes(t, template), container["volumeMounts"].([]any), policyIngressPods(t, m, listener, core.DefaultListenerPort)
	}
	env, volumes, mounts, callers := render(func(a *gcp.DispatchArgs) {
		setListenerAsksServiceEnds(a)
		a.ListenerAsksServiceEnds = false
	})
	plainEnv, plainVolumes, plainMounts, plainCallers := render(func(*gcp.DispatchArgs) {})
	require.Equal(t, plainEnv, env, "a broker for Dispatch alone changes nothing at the listener")
	require.Equal(t, plainVolumes, volumes)
	require.Equal(t, plainMounts, mounts)
	require.Equal(t, plainCallers, callers)

	wantEnv := maps.Clone(env)
	wantEnv["ENVOY_AGENT_SECRETS_URL"] = "https://example-broker.internal.example"
	wantEnv["ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = "/var/run/secrets/dispatch/agent-secrets-account-token"
	wantEnv["ENVOY_OWN_SERVICE_URL"] = "http://example-dispatch-listener.dispatch.svc.cluster.local:9020"
	wantVolumes := maps.Clone(volumes)
	wantVolumes["agent-secrets-account-token"] = map[string]any{"name": "agent-secrets-account-token", "projected": map[string]any{"sources": []any{
		map[string]any{"serviceAccountToken": map[string]any{"audience": "example-broker-audience", "expirationSeconds": 3600.0, "path": "agent-secrets-account-token"}},
	}}}
	asking, askingVolumes, askingMounts, askingCallers := render(setListenerAsksServiceEnds)
	require.Equal(t, wantEnv, asking)
	require.Equal(t, wantVolumes, askingVolumes)
	require.Equal(t, append(mounts, map[string]any{"name": "agent-secrets-account-token", "mountPath": "/var/run/secrets/dispatch", "readOnly": true}), askingMounts)
	require.Equal(t, append(callers, listener), askingCallers, "a new copy reads the listener's own Service")
}
