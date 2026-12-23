package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

var dispatchAgentTokenPassword = dispatchResourceName{randomPasswordType, "example-dispatch-agent-token"}

func dispatchSharedAgentTokenArgs(shared bool) *gcp.DispatchArgs {
	args := dispatchArgs()
	args.SharedAgentToken = pulumi.BoolRef(shared)
	return args
}

func TestDispatchWithoutASharedAgentTokenGeneratesAndRendersNone(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchSharedAgentTokenArgs(false), true)
	require.NoError(t, err)

	require.Equal(t, dispatchGoldenWithout(t, dispatchAgentTokenPassword), dispatchRegistrations(m))
	require.ElementsMatch(t, []string{"DATABASE_URL", "DISPATCH_SIGNING_KEY", "DISPATCH_PUSH_VAPID_KEY", "DISPATCH_SIGNIN_CLIENT_SECRET"},
		secretDataKeys(dispatchSecretData(t, m)), "the Secret example-dispatch-dispatch holds no DISPATCH_AGENT_TOKEN")

	for _, deployment := range registrationNames(registrationsOf(m, deploymentType)) {
		for container, fields := range podProbes(t, m, deployment) {
			raw, ok := fields["env"]
			if !ok {
				continue
			}
			env, ok := raw.([]any)
			require.True(t, ok, "%s's container %s has an environment of known entries, not %v", deployment, container, raw)
			for _, item := range env {
				require.NotEqual(t, "DISPATCH_AGENT_TOKEN", item.(map[string]any)["name"],
					"%s's container %s sets DISPATCH_AGENT_TOKEN", deployment, container)
			}
		}
	}
	app := appEnv(t, m)
	for _, key := range []string{"DATABASE_URL", "DISPATCH_SIGNING_KEY", "DISPATCH_PUSH_VAPID_KEY"} {
		require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": key}, app[key],
			"the app's container still reads %s from the Secret example-dispatch-dispatch", key)
	}
}

func TestDispatchSharedAgentTokenTrueRendersAsUnset(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchSharedAgentTokenArgs(true), true)
	require.NoError(t, err)

	require.Equal(t, readGolden(t, "dispatch-registrations.golden"), dispatchRegistrations(m))
	require.ElementsMatch(t, []string{"DATABASE_URL", "DISPATCH_AGENT_TOKEN", "DISPATCH_SIGNING_KEY", "DISPATCH_PUSH_VAPID_KEY", "DISPATCH_SIGNIN_CLIENT_SECRET"},
		secretDataKeys(dispatchSecretData(t, m)), "the Secret example-dispatch-dispatch holds DISPATCH_AGENT_TOKEN, as with the input unset")
	requirePodGolden(t, m, "example-dispatch", "dispatch-pod.golden")
}

func TestConstructOutputsNoSharedAgentToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		preview bool
	}{{"an update", false}, {"a preview", true}} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["sharedAgentToken"] = property.New(false)
			m := newMocks()
			m.Preview = row.preview
			response, err := constructDispatchOnMocks(t, m, inputs)
			require.NoError(t, err)
			require.NotContains(t, registrationNames(registrationsOf(m, randomPasswordType)), dispatchAgentTokenPassword.name,
				"no agent token is generated")
			value, ok := response.State.GetOk("agentToken")
			require.True(t, ok, "agentToken is in the state")
			require.True(t, value.IsString(), "agentToken is a known string, not %s", value)
			require.Equal(t, "", value.AsString(), "agentToken is the empty string")
		})
	}
}
