package staticcensus_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/staticcensus"
)

func hub(t *testing.T) core.Authorization {
	t.Helper()
	listener, ok := core.KindGrant(core.KindListener, "example-listener", false)
	require.True(t, ok)
	sessions := core.SessionPermissions()
	return core.Authorization{
		Users: []core.User{
			{Name: "example-listener", NKey: "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", Publish: &listener.Publish, Subscribe: &listener.Subscribe},
			{Name: "example-sessions", NKey: "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5", Publish: &sessions.Publish, Subscribe: &sessions.Subscribe},
		},
		NoAuthUser: "example-sessions",
	}
}

func withCallout(a core.Authorization) core.Authorization {
	a.Users = append(a.Users, core.User{
		Name: "example-auth", NKey: "UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ",
		Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
	})
	a.Callout = &core.AuthCallout{
		Issuer:      "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G",
		XKey:        "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL",
		ServiceUser: "example-auth",
	}
	return a
}

// The static user census refuses a key and a form it does not know, so it must read each auth.conf
// the hub renders, every user under its name: a hub with a callout, each layout step of one with a
// websocket listener, and the file a private hub's start script writes. The break it catches is a
// key or a form that the render gains and the census lacks.
func TestTheStaticUserCensusReadsEachRenderedAuthConf(t *testing.T) {
	t.Parallel()
	hubs := map[string]core.Authorization{"callout": withCallout(hub(t))}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		a := withCallout(hub(t))
		a.Layout, a.EdgeMachines, a.StaticUsersTCPOnly = step, []string{"example-edge"}, true
		hubs[string(step)] = a
	}
	texts := map[string]string{}
	for name, a := range hubs {
		text, err := a.Render(nil)
		require.NoError(t, err, name)
		texts[name] = text
	}
	private := withCallout(core.Authorization{PrivateProjects: true})
	script, err := private.StartScript(nil, nil, "/tmp/nats.conf")
	require.NoError(t, err)
	_, quoted, _ := strings.Cut(script, "printf '%s' '")
	texts["private start script"], _, _ = strings.Cut(quoted, "' > ")

	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rendered, err := core.ConfUsers([]byte(text))
			require.NoError(t, err)
			require.NotEmpty(t, rendered)
			var want []string
			for _, user := range rendered {
				want = append(want, "static:"+user.Name)
			}
			users, err := staticcensus.ReadStaticUsers(text)
			require.NoError(t, err)
			publishers, _ := users.Judge(staticcensus.Family{Capture: ">"}, ">")
			require.Equal(t, want, publishers, "each rendered user publishes somewhere, under its name")
		})
	}
}
