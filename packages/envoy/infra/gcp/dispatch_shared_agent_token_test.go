package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

// dispatchAgentTokenPassword is the RandomPassword the shared agent token is generated as, under
// the name the registration golden holds.
var dispatchAgentTokenPassword = dispatchResourceName{randomPasswordType, "example-dispatch-agent-token"}

// dispatchSharedAgentTokenArgs is dispatchArgs with sharedAgentToken set to shared.
func dispatchSharedAgentTokenArgs(shared bool) *gcp.DispatchArgs {
	args := dispatchArgs()
	args.SharedAgentToken = pulumi.BoolRef(shared)
	return args
}

// With sharedAgentToken false the component generates no shared agent token and renders it
// nowhere: no RandomPassword <hostname>-agent-token, no DISPATCH_AGENT_TOKEN key in the Secret
// <hostname>-dispatch, and no DISPATCH_AGENT_TOKEN on any container or init container of any
// Deployment it registers. Everything else registers as the default inputs register it, under the
// names and parents TestDispatchRegistrationsMatchTheGolden pins: the comparison is of the whole
// registration set, so the password registering, or any other resource going missing, is a line
// it does not hold. The database password, the signing key and the listener's token are still
// generated, and the app's container still reads the Secret's other keys.
func TestDispatchWithoutASharedAgentTokenGeneratesAndRendersNone(t *testing.T) {
	m, err := runDispatch(t, dispatchSharedAgentTokenArgs(false), true)
	require.NoError(t, err)

	require.Equal(t, dispatchGoldenWithout(t, dispatchAgentTokenPassword), dispatchRegistrations(m))
	require.ElementsMatch(t, []string{"example-dispatch-password", "example-dispatch-signing-key", "example-dispatch-listener-token"},
		registrationNames(registrationsOf(m, randomPasswordType)), "the database password, the signing key and the listener's token, and no agent token")
	require.ElementsMatch(t, []string{"DATABASE_URL", "DISPATCH_SIGNING_KEY", "DISPATCH_SIGNIN_CLIENT_SECRET"},
		secretDataKeys(dispatchSecretData(t, m)), "the Secret example-dispatch-dispatch holds no DISPATCH_AGENT_TOKEN")

	deployments := registrationNames(registrationsOf(m, deploymentType))
	require.ElementsMatch(t, []string{"example-dispatch", "example-dispatch-tailnet", "example-dispatch-listener"}, deployments,
		"the app, the front door and the listener are every Deployment the component registers")
	for _, deployment := range deployments {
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
	for _, key := range []string{"DATABASE_URL", "DISPATCH_SIGNING_KEY"} {
		require.Equal(t, map[string]any{"name": "example-dispatch-dispatch", "key": key}, app[key],
			"the app's container still reads %s from the Secret example-dispatch-dispatch", key)
	}
}

// sharedAgentToken true is the value an unset input has: the component registers exactly the
// default declaration (TestDispatchRegistrationsMatchTheGolden's golden), the Secret
// <hostname>-dispatch holds the four keys the default inputs give it, DISPATCH_AGENT_TOKEN among
// them, and the app's pod is the default's byte for byte (TestDispatchPodMatchesGolden's golden).
// So a stack that writes true down changes nothing.
func TestDispatchSharedAgentTokenTrueRendersAsUnset(t *testing.T) {
	m, err := runDispatch(t, dispatchSharedAgentTokenArgs(true), true)
	require.NoError(t, err)

	require.Equal(t, readGolden(t, "dispatch-registrations.golden"), dispatchRegistrations(m))
	require.ElementsMatch(t, []string{"DATABASE_URL", "DISPATCH_AGENT_TOKEN", "DISPATCH_SIGNING_KEY", "DISPATCH_SIGNIN_CLIENT_SECRET"},
		secretDataKeys(dispatchSecretData(t, m)), "the Secret example-dispatch-dispatch holds DISPATCH_AGENT_TOKEN, as with the input unset")
	requirePodGolden(t, m, "example-dispatch", "dispatch-pod.golden")
}

// Over the wire a consumer's SDK uses, sharedAgentToken false reaches the component, which
// generates no agent token, and the agentToken output is an explicit empty string, as under
// clusterOnly (TestConstructOutputsTheClusterOnlyState): present and known, the same value in a
// preview and in an update, where a field left unset would await as unknown.
func TestConstructOutputsNoSharedAgentToken(t *testing.T) {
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
