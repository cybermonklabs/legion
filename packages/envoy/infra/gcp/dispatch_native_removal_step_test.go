package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// In each mode that runs Dispatch, the app's container carries DISPATCH_NATIVE_REMOVAL_STEP right
// after DISPATCH_LISTEN_HOST: off with nativeRemovalStep unset, and on with it true. It is never
// absent, so that a later Dispatch build that refuses to start without the setting can reach a
// stack. The listener's and the front door's pods are the defaults' own. clusterOnly refuses the
// input (TestDispatchClusterOnlyRefusesEveryDispatchInput).
func TestTheDispatchComponentRendersTheNativeRemovalStep(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			unset, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			require.Equal(t, "off", appEnv(t, unset)["DISPATCH_NATIVE_REMOVAL_STEP"])
			requireRightAfter(t, unset, "DISPATCH_LISTEN_HOST", "DISPATCH_NATIVE_REMOVAL_STEP")

			args := mode.args()
			args.NativeRemovalStep = true
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, "on", appEnv(t, m)["DISPATCH_NATIVE_REMOVAL_STEP"])
			requireRightAfter(t, m, "DISPATCH_LISTEN_HOST", "DISPATCH_NATIVE_REMOVAL_STEP")
			if mode.defaults {
				requirePodGolden(t, m, "example-dispatch-listener", "dispatch-listener-pod.golden")
				requirePodGolden(t, m, "example-dispatch-tailnet", "dispatch-tailnet-pod.golden")
			}
		})
	}
}
