package staticcensus_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
	"github.com/sjawhar/envoy/staticcensus"
)

func user(t *testing.T, name string, grant core.Permissions) core.User {
	t.Helper()
	pair, err := nkeys.CreateUser()
	require.NoError(t, err)
	key, err := pair.PublicKey()
	require.NoError(t, err)
	return core.User{Name: name, NKey: key, Publish: &grant.Publish, Subscribe: &grant.Subscribe}
}

func hub(t *testing.T) core.Authorization {
	t.Helper()
	const machine = "example-{1}"
	edge, err := core.EdgePermissions("example-edge", []string{"PRIV"})
	require.NoError(t, err)
	users := []core.User{user(t, "edge", edge)}
	for _, kind := range []core.UserKind{
		core.KindHost, core.KindListenerHost, core.KindDispatch, core.KindDaemon, core.KindClickHouse, core.KindListener, core.KindSession,
	} {
		grant, ok := core.KindGrant(kind, machine, false)
		require.True(t, ok, kind)
		users = append(users, user(t, strings.ToLower(string(kind)), grant))
	}
	return core.Authorization{Users: users, NoAuthUser: strings.ToLower(string(core.KindSession))}
}

func withCallout(t *testing.T, a core.Authorization) core.Authorization {
	t.Helper()
	a.Users = append(a.Users, user(t, "auth", core.Permissions{
		Publish: core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
	}))
	a.Callout = &core.AuthCallout{
		Issuer:      "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G",
		XKey:        "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL",
		ServiceUser: "auth",
	}
	return a
}

// The static user census refuses a key and a form it does not know, so it must read each auth.conf
// the hub renders, every user under its name: a hub with a user of each kind and a callout, each
// layout step of one with a websocket listener, a hub of each login level's form, both sides of the
// link between two hubs, and the file a private hub's start script writes.
// The break it catches is a key or a form that the render gains and the census lacks.
func TestTheStaticUserCensusReadsEachRenderedAuthConf(t *testing.T) {
	t.Parallel()
	hubs := map[string]core.Authorization{
		"callout": withCallout(t, hub(t)),
		"private": withCallout(t, core.Authorization{PrivateProjects: true}),
	}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		a := withCallout(t, hub(t))
		a.Layout, a.EdgeMachines, a.StaticUsersTCPOnly = step, []string{"example-edge"}, true
		for _, call := range natsgrant.FanoutCalls() {
			a.StaticPublishDeny = append(a.StaticPublishDeny, call.Subject)
		}
		hubs[string(step)] = a
	}
	native := withCallout(t, core.Authorization{})
	native.Layout = natslayout.StepNative
	hubs[string(native.Layout)] = native
	linkKey := user(t, "", core.Permissions{}).NKey
	native.Link = &core.HubLink{Key: linkKey}
	hubs["the new side of the link"] = native
	old := withCallout(t, hub(t))
	old.Link = &core.HubLink{NewServers: "new-hub:7422"}
	hubs["the old side of the link"] = old
	for _, level := range []int{0, natslevel.Newest()} {
		a := withCallout(t, hub(t))
		a.LoginLevel = &level
		hubs[fmt.Sprintf("login level %d", level)] = a
	}
	for name, a := range hubs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text, err := a.Render(nil)
			if a.PrivateProjects {
				text, err = a.StartScript(nil, nil, "/tmp/nats.conf")
				_, text, _ = strings.Cut(text, "printf '%s' '")
				text, _, _ = strings.Cut(text, "' > ")
			}
			require.NoError(t, err)
			users, err := staticcensus.ReadStaticUsers(text)
			require.NoError(t, err)
			var want []string
			for _, u := range a.Users {
				want = append(want, "static:"+u.Name)
			}
			publishers, _ := users.Judge(staticcensus.Family{Capture: ">"}, ">")
			require.ElementsMatch(t, want, publishers, "each rendered user publishes somewhere, under its name")
		})
	}
}
