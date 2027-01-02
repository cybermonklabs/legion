package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

func TestDispatchReachesSessionsThroughNATSAlone(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	args.MigrateStep = true
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, "on", listenerEnv(t, m)["ENVOY_DISPATCH_ENDPOINTS"])

	for name, template := range map[string]map[string]any{
		"the app":         deploymentPodTemplate(t, m, "example-dispatch"),
		"the migrate Job": renderedPodTemplate(m.One(t, dispatchMigrateJobType)),
	} {
		env := containerEnv(t, podContainer(t, template, "envoy-dispatch"))
		for _, variable := range []string{"DISPATCH_SESSION_DELIVERY", "ENVOY_DISPATCH_ENDPOINTS", "ENVOY_URL", "ENVOY_TOKEN", "ENVOY_ACCOUNT_TOKEN_FILE"} {
			require.NotContains(t, env, variable, name)
		}
		require.NotContains(t, podVolumes(t, template), "envoy-listener-account-token", name)
	}

	args = dispatchArgs()
	args.NatsAudience = ""
	_, err = gcp.ResolveDispatch(args)
	requireInputError(t, err, "natsAudience")
	require.ErrorContains(t, err, "natsAudience is required")
}
