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

// The chart renders the new hub's side into its Service and its auth.conf, and its StatefulSet as it is
// without the input, so the input comes and goes without a restart. The old hub's side is one variable of
// its servers, from a Secret that may be gone.
func TestTheChartRendersBothSidesOfTheHubLink(t *testing.T) {
	keys := newLiveHubKeys(t)
	render := func(args *gcp.ClusteredNatsHubArgs, link *gcp.ClusteredHubLinkArgs) *clusteredHubRender {
		args.HubLink = link
		return renderClusteredHubArgs(t, keys, args)
	}
	open, closed := render(newHubArgs(nil), nil), render(newHubArgs(nil), newHubLink())
	require.Equal(t, open.one(t, "StatefulSet", open.release), closed.one(t, "StatefulSet", closed.release))
	require.Equal(t, open.natsConf, closed.natsConf)
	require.NotContains(t, closed.natsConf, "leafnodes")
	require.Contains(t, closed.authConf, "leafnodes {")
	require.NoError(t, core.RenderedHubConfigRefusal(closed.natsConf, map[string]string{clusteredHubAuthConfKey: closed.authConf}))
	require.Len(t, servicePorts(t, open), 1)
	require.Len(t, servicePorts(t, closed), 2)
	require.EqualValues(t, 4222, servicePorts(t, closed)["nats"])
	require.EqualValues(t, 7422, servicePorts(t, closed)["hub-link"])

	old, linked := render(liveHubArgs(keys), nil), render(liveHubArgs(keys), oldHubLink())
	require.Equal(t, servicePorts(t, old), servicePorts(t, linked))
	require.Equal(t, old.authConf, linked.authConf)
	require.Contains(t, linked.container(t, "nats")["env"], map[string]any{"name": "NATS_HUB_LINK_SEED", "valueFrom": map[string]any{
		"secretKeyRef": map[string]any{"name": "envoy-hub-link", "key": "seed", "optional": true},
	}})
}
