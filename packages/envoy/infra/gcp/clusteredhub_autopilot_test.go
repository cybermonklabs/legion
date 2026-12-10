package gcp

import (
	"math/big"
	"testing"

	"github.com/stretchr/testify/require"
)

// A pod's effective request of each resource is the larger of its app containers' requests summed
// and its largest init container's request, as the scheduler and Autopilot count it: an init
// container smaller than the sum changes nothing, and one larger decides. The hub pod's start gate
// is smaller than the reloader and the exporter together, which every hub pod runs beside
// nats-server, so it never decides a hub pod's effective request, and natsCpu 100m is refused at
// 150m as it was before the gate. Without the rule effectiveRequest does not exist and the test
// does not build; with the gate summed into the pod as a sidecar is, natsCpu 100m would reach the
// 250m floor and be taken, and the refusal row fails; with an init container's request taken in
// place of the sum, the smaller-init row fails.
func TestThePodsEffectiveRequestIsTheLargerOfItsAppSumAndItsLargestInitContainer(t *testing.T) {
	t.Parallel()
	q := func(s string) *big.Rat {
		v, err := quantityValue(s)
		require.NoError(t, err)
		return v
	}
	for _, row := range []struct {
		name, sum string
		inits     []string
		want      string
	}{
		{"no init container", "300m", nil, "300m"},
		{"an init container smaller than the sum changes nothing", "300m", []string{"50m"}, "300m"},
		{"an init container as large as the sum", "300m", []string{"300m"}, "300m"},
		{"an init container larger than the sum decides", "300m", []string{"50m", "1"}, "1"},
		{"memory, the largest init container deciding", "192Mi", []string{"64Mi", "256Mi"}, "256Mi"},
	} {
		inits := make([]*big.Rat, len(row.inits))
		for i, request := range row.inits {
			inits[i] = q(request)
		}
		got := effectiveRequest(q(row.sum), inits...)
		require.Zero(t, q(row.want).Cmp(got), "%s: got %s, want %s", row.name, got.RatString(), row.want)
	}

	sidecarsCPU := new(big.Rat).Add(q(clusteredHubReloaderCPU), q(clusteredHubExporterCPU))
	sidecarsMemory := new(big.Rat).Add(q(clusteredHubReloaderMemory), q(clusteredHubExporterMemory))
	require.Negative(t, q(clusteredHubStartGateCPU).Cmp(sidecarsCPU), "the start gate's CPU is below the sidecars' sum")
	require.Negative(t, q(clusteredHubStartGateMemory).Cmp(sidecarsMemory), "the start gate's memory is below the sidecars' sum")
	cpu := "100m"
	_, _, err := clusteredHubPod(&ClusteredNatsHubArgs{NatsCpu: &cpu}, "2Gi")
	require.ErrorContains(t, err, `natsCpu "100m" must be at least 150m`)
	require.ErrorContains(t, err, "with the reloader's 50m and the exporter's 50m the hub pod would request less than 250m")
}
