package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

var taskCreationSettings = []struct {
	input  string
	env    string
	enable func(*gcp.DispatchArgs)
}{
	{"createTaskPullRequest", "DISPATCH_CREATE_TASK_PULL_REQUEST", func(a *gcp.DispatchArgs) { a.CreateTaskPullRequest = true }},
	{"createTaskQualifiedNeeds", "DISPATCH_CREATE_TASK_QUALIFIED_NEEDS", func(a *gcp.DispatchArgs) { a.CreateTaskQualifiedNeeds = true }},
}

func TestDispatchRendersTaskCreationSettingsOnlyInTheApp(t *testing.T) {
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
			unset, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			for _, setting := range taskCreationSettings {
				t.Run(setting.input, func(t *testing.T) {
					require.NotContains(t, appEnv(t, unset), setting.env)
					args := mode.args()
					setting.enable(args)
					enabled, err := runDispatch(t, args, true)
					require.NoError(t, err)
					require.Equal(t, "on", appEnv(t, enabled)[setting.env])
					requireOnlyTheAppEnvDiffers(t, unset, enabled, setting.env)
				})
			}
		})
	}
}

func TestConstructRendersTaskCreationSettingsOnlyWhenTrue(t *testing.T) {
	t.Parallel()
	unset, _, err := constructDispatch(t, dispatchConstructBaseInputs(), false)
	require.NoError(t, err)
	for _, setting := range taskCreationSettings {
		t.Run(setting.input, func(t *testing.T) {
			require.NotContains(t, appEnv(t, unset), setting.env)
			inputs := dispatchConstructBaseInputs()
			inputs[setting.input] = property.New(false)
			disabled, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			requireOnlyTheAppEnvDiffers(t, unset, disabled)

			inputs[setting.input] = property.New(true)
			enabled, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			require.Equal(t, "on", appEnv(t, enabled)[setting.env])
			requireOnlyTheAppEnvDiffers(t, unset, enabled, setting.env)
		})
	}
}
