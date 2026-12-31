package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

const defaultRenderGolden = "default-render-main.golden"

func rendered(t *testing.T, kind core.UserKind, machineID string, githubWebhook bool) core.Permissions {
	t.Helper()
	grant, ok := core.KindGrant(kind, machineID, githubWebhook)
	require.True(t, ok, "%s has no grant", kind)
	return grant
}

// fanoutDenies are the publish denies of a static user that holds the whole grant of its kind at a layout
// step: the render refuses one that can reach fan-out's readers there.
var fanoutDenies = []string{"$JS.API.CONSUMER.>", "$JS.ACK.>"}

func defaultRenderInput(t *testing.T) core.Authorization {
	t.Helper()
	edge, err := core.EdgePermissions("example-edge", []string{"PRIV"})
	require.NoError(t, err)
	keyed := func(name, nkey string, p core.Permissions) core.User {
		return core.User{Name: name, NKey: nkey, Publish: &p.Publish, Subscribe: &p.Subscribe, HasSeed: true}
	}
	sessions := core.SessionPermissions()
	return core.Authorization{
		Users: []core.User{
			keyed("example-listener", "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", rendered(t, core.KindListener, "example-listener", false)),
			keyed("example-listener-host", "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", rendered(t, core.KindListenerHost, "example-listener-host", false)),
			keyed("example-webhook", "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG", rendered(t, core.KindListenerHost, "example-webhook", true)),
			keyed("example-dispatch", "UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ", rendered(t, core.KindDispatch, "example-dispatch", false)),
			keyed("example-host", "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD", rendered(t, core.KindHost, "example-host", false)),
			keyed("example-daemon", "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF", core.DaemonPermissions()),
			keyed("example-edge", "UD466L6EBCM3YY5HEGHJANNTN4LSKTSUXTH7RILHCKEQMQHTBNLHJJXT", edge),
			{Name: "example-sessions", NKey: "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5", Publish: &sessions.Publish, Subscribe: &sessions.Subscribe},
			authService(),
		},
		NoAuthUser: "example-sessions",
		Callout:    &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
	}
}
