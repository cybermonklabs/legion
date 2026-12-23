package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

// A listener pod's grace answers to its stop alone: the preStop wait plus
// ClusteredHubListenerShutdownSeconds, which is cmd/listener's stopBudget
// (packages/envoy/cmd/listener/main.go) and which that package's
// TestListenerPodGracesCoverTheStopBudget holds. No deadline of the listener's own bounds it,
// since a replacement stands by for the machine's delivery lease for as long as it runs
// (cmd/listener/lease.go). The listener's durableTakeoverAlarmAfter (135 s,
// cmd/listener/receive.go) bounds no stop either: it times how long a listener has waited on a
// binding a pre-lease listener build holds, during the first roll onto the
// lease, when the pod being replaced runs that older build's grace, and how long its reads,
// creations, policy corrections or subscribes of the durable have failed, after which a lease
// holder gives the lease up.
//
// Both listener pods wait to become Ready while a required copied bucket is missing:
// /healthz answers 503 "waiting" until the operator provisions it, then 503 "starting" until
// the listener can serve and the interest copy's first read completes. Neither wait imposes a
// deadline on the old pod's stop; the replacement waits for the delivery lease without one.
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
		} else {
			require.Equal(t, 35.0, grace, "%s keeps the app's own grace, the one stopGrace pins", pod.name)
		}
		read++
		t.Logf("%s: terminationGracePeriodSeconds %.0f, preStop %.0f s", pod.name, grace, wait)
	}
	require.Equal(t, 3, read, "the two listener pods and the app pod were read")
	t.Logf("%d pod template(s) examined", read)
}
