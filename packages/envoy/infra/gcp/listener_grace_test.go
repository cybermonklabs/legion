package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

const listenerDurableBindDeadlineSeconds = 135.0

// If this test fails because it is brittle, delete it.
func TestDispatchAndClusteredHubListenerPodsStopInsideTheirGrace(t *testing.T) {
	t.Parallel()
	hub := runClusteredHub(t, clusteredArgs())
	dispatch, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)

	pods := []struct {
		name      string
		container string
		listener  bool
		template  map[string]any
	}{
		{clusteredListenerName, "listener", true, deploymentPodTemplate(t, hub, clusteredListenerName)},
		{"example-dispatch-listener", "envoy-listener", true, deploymentPodTemplate(t, dispatch, "example-dispatch-listener")},
		{"example-dispatch", "envoy-dispatch", false, deploymentPodTemplate(t, dispatch, "example-dispatch")},
	}

	read := 0
	for _, pod := range pods {
		grace := pod.template["spec"].(map[string]any)["terminationGracePeriodSeconds"].(float64)
		wait := preStopSeconds(t, podContainer(t, pod.template, pod.container))
		if pod.listener {
			require.Equal(t, float64(gcp.ClusteredHubListenerGraceSeconds), grace, "%s carries the listener's grace", pod.name)
			require.LessOrEqual(t, wait+float64(gcp.ClusteredHubListenerShutdownSeconds), grace,
				"%s: its preStop wait and the listener's own stop", pod.name)
			require.Less(t, grace, listenerDurableBindDeadlineSeconds,
				"%s keeps its grace under the deadline a starting listener waits the durable out for", pod.name)
		} else {
			require.Equal(t, 60.0, grace, "%s keeps the app's own grace, its 5 s preStop wait and the 55 s of envoy-dispatch's shutdown (dispatchStopGraceSeconds)", pod.name)
		}
		read++
		t.Logf("%s: terminationGracePeriodSeconds %.0f, preStop %.0f s", pod.name, grace, wait)
	}
	require.Equal(t, 3, read, "the two listener pods and the app pod were read")
	t.Logf("%d pod template(s) examined", read)
}
