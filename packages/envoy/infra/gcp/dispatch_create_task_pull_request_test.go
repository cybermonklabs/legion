package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

const createTaskPullRequestEnv = "DISPATCH_CREATE_TASK_PULL_REQUEST"

func TestDispatchRendersCreateTaskPullRequestOnlyInTheApp(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name string
		args func() *gcp.DispatchArgs
	}{
		{"tailnet with sign-in", dispatchArgs},
		{"tailnet without sign-in", dispatchTailnetWithoutSignInArgs},
		{"tailnet with a public origin", dispatchFrontDoorPublicOriginArgs},
		{"public origin without a front door", dispatchPublicOriginArgs},
		{"Identity-Aware Proxy", dispatchIAPArgs},
		{"sandbox", dispatchSandboxArgs},
	} {
		t.Run(mode.name, func(t *testing.T) {
			args := mode.args()
			unset, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.NotContains(t, appEnv(t, unset), createTaskPullRequestEnv)

			args = mode.args()
			args.CreateTaskPullRequest = true
			enabled, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, "on", appEnv(t, enabled)[createTaskPullRequestEnv])
			requireOnlyTheAppEnvDiffers(t, unset, enabled, createTaskPullRequestEnv)
		})
	}
}

func TestConstructRendersCreateTaskPullRequestOnlyWhenTrue(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	unset, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	require.NotContains(t, appEnv(t, unset), createTaskPullRequestEnv)

	inputs["createTaskPullRequest"] = property.New(false)
	disabled, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	requireOnlyTheAppEnvDiffers(t, unset, disabled)

	inputs["createTaskPullRequest"] = property.New(true)
	enabled, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	require.Equal(t, "on", appEnv(t, enabled)[createTaskPullRequestEnv])
	requireOnlyTheAppEnvDiffers(t, unset, enabled, createTaskPullRequestEnv)
}
