//go:build natslive

package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
)

func servicePorts(t *testing.T, r *clusteredHubRender) map[any]any {
	t.Helper()
	ports := map[any]any{}
	for _, port := range dig(t, r.one(t, "Service", r.settings.ServiceName), "spec", "ports").([]any) {
		ports[dig(t, port, "name")] = dig(t, port, "port")
	}
	return ports
}

func TestTheChartRendersBothSidesOfTheHubLink(t *testing.T) {
	keys := newLiveHubKeys(t)
	render := func(args *gcp.ClusteredNatsHubArgs, link *gcp.ClusteredHubLinkArgs) *clusteredHubRender {
		r := renderClusteredHubArgs(t, keys, linkedArgs(args, link))
		require.NoError(t, core.RenderedHubConfigRefusal(r.natsConf, map[string]string{clusteredHubAuthConfKey: r.authConf}))
		return r
	}
	plain, linked := render(newServersArgs(), nil), render(newServersArgs(), newHubLink())
	require.Equal(t, plain.one(t, "StatefulSet", plain.release), linked.one(t, "StatefulSet", linked.release))
	require.Equal(t, plain.natsConf, linked.natsConf)
	ports := servicePorts(t, plain)
	ports["hub-link"] = float64(7422)
	require.EqualValues(t, ports, servicePorts(t, linked))

	old := render(liveHubArgs(keys), nil)
	seeded, opened := render(liveHubArgs(keys), oldHubLink("")), render(liveHubArgs(keys), oldHubLink("envoy-new-nats.envoy-new:7422"))
	require.Equal(t, old.authConf, seeded.authConf)
	require.Equal(t, servicePorts(t, old), servicePorts(t, opened))
	require.Contains(t, seeded.container(t, "nats")["env"], map[string]any{"name": "NATS_HUB_LINK_SEED", "valueFrom": map[string]any{
		"secretKeyRef": map[string]any{"name": "envoy-hub-link", "key": "seed", "optional": true},
	}})
	require.Equal(t, seeded.one(t, "StatefulSet", seeded.release), opened.one(t, "StatefulSet", opened.release))
}
