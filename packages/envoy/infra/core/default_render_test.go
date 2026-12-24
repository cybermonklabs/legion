package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

// defaultRenderGolden is a frozen render of defaultRenderInput without the barrier deny, Dispatch's
// two reads of the control store and catch-up's three Dispatch rows, which no -update flag rewrites.
const defaultRenderGolden = "default-render-main.golden"

// defaultRenderInput is a hub-shaped authorization with a callout whose users take every
// permission function of this package that a hub renders: a listener's own user, a listener's
// host user, the webhook listener's, Dispatch's, a host's, a daemon's, an edge listener's and the
// session user, beside the auth service's. Its keys are public keys only.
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
			keyed("example-listener", "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", core.ListenerPermissions("example-listener")),
			keyed("example-listener-host", "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", core.ListenerHostPermissions("example-listener-host")),
			keyed("example-webhook", "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG", core.WebhookListenerHostPermissions("example-webhook")),
			keyed("example-dispatch", "UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ", core.DispatchPermissions("example-dispatch")),
			keyed("example-host", "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD", core.HostPermissions("example-host")),
			keyed("example-daemon", "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF", core.DaemonPermissions()),
			keyed("example-edge", "UD466L6EBCM3YY5HEGHJANNTN4LSKTSUXTH7RILHCKEQMQHTBNLHJJXT", edge),
			{Name: "example-sessions", NKey: "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5", Publish: &sessions.Publish, Subscribe: &sessions.Subscribe},
			authService(),
		},
		NoAuthUser: "example-sessions",
		Callout:    &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
	}
}
