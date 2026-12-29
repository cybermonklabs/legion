package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
)

func TestDispatchGetsItsMachineIDOnlyWithItsOwnReplyInbox(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			unset, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			require.NotContains(t, appEnv(t, unset), "ENVOY_MACHINE_ID")

			args := mode.args()
			args.OwnReplyInbox = true
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, "example-dispatch", appEnv(t, m)["ENVOY_MACHINE_ID"])
			require.Equal(t, listenerEnv(t, unset), listenerEnv(t, m), "the input changes the app alone")
		})
	}
}

func TestTheMigrateJobGetsTheMachineIDOnlyWithOwnReplyInbox(t *testing.T) {
	t.Parallel()
	jobEnv := func(on bool) map[string]any {
		m := runDispatchWithMigrateStep(t, func(a *gcp.DispatchArgs) { a.OwnReplyInbox = on })
		return containerEnv(t, podContainer(t, renderedPodTemplate(m.One(t, dispatchMigrateJobType)), "envoy-dispatch"))
	}
	require.NotContains(t, jobEnv(false), "ENVOY_MACHINE_ID")
	require.Equal(t, "example-dispatch", jobEnv(true)["ENVOY_MACHINE_ID"])
}
