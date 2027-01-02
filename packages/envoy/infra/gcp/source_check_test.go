package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClusteredListenersRenderTheirSourceCheck(t *testing.T) {
	t.Parallel()
	for _, place := range clusteredListenerPlaces {
		for _, enabled := range []bool{false, true} {
			args := clusteredArgs()
			listener := place.at(args)
			listener.SourceCheck = enabled
			m := runClusteredHub(t, args)
			env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, clusteredListenerName), "listener"))
			if enabled {
				require.Equal(t, "true", env["ENVOY_LISTENER_SOURCE_CHECK"])
			} else {
				require.NotContains(t, env, "ENVOY_LISTENER_SOURCE_CHECK")
			}
		}
	}
}

func TestDispatchRendersSourceCheckOnlyForItsListener(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		args := dispatchArgs()
		args.SourceCheck = enabled
		m, err := runDispatch(t, args, true)
		require.NoError(t, err)
		if enabled {
			require.Equal(t, "true", listenerEnv(t, m)["ENVOY_LISTENER_SOURCE_CHECK"])
		} else {
			require.NotContains(t, listenerEnv(t, m), "ENVOY_LISTENER_SOURCE_CHECK")
		}
		require.NotContains(t, appEnv(t, m), "ENVOY_LISTENER_SOURCE_CHECK")
	}
}
