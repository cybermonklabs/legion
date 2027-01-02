package gcp_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natslevel"
)

func loginLevelNames() map[string]*int {
	return map[string]*int{"none": nil, "0": pulumi.IntRef(0), "1": pulumi.IntRef(1)}
}

type loginSetting struct {
	level *int
	judge bool
}

func loginSettings() map[string]loginSetting {
	settings := map[string]loginSetting{}
	for name, level := range loginLevelNames() {
		settings[name] = loginSetting{level: level}
		settings[name+"/judge"] = loginSetting{level: level, judge: true}
	}
	return settings
}

// The hub's file is core's text for the same users, level and layout step, byte for byte, and beside it
// only the entry by which a file with a level or accounts names itself.
func TestLoginLevelClusteredHubRendersCoresText(t *testing.T) {
	t.Parallel()
	for name, login := range loginSettings() {
		level := login.level
		for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold} {
			t.Run(fmt.Sprintf("level=%s/step=%s", name, step), func(t *testing.T) {
				t.Parallel()
				args := accountLayoutArgs()
				args.ProtectedConsumers, args.SessionUser = nil, nil
				args.Users = []gcp.NATSUserArgs{
					{Name: "example-host-a", NKey: keyA, MachineID: pulumi.StringRef("example-host-a")},
					{Name: "example-dispatch", NKey: keyC, DispatchMachineID: pulumi.StringRef("example-dispatch")},
					authServiceUser(),
				}
				args.LoginLevel, args.LoginJudge, args.AccountLayout = level, login.judge, string(step)
				hub, err := gcp.ResolveClusteredNatsHub(args)
				require.NoError(t, err)

				host, _ := core.KindGrant(core.KindHost, "example-host-a", false)
				dispatch, _ := core.KindGrant(core.KindDispatch, "example-dispatch", false)
				header, _, _ := strings.Cut(hub.AuthConf, "\n")
				want, err := core.Authorization{
					Users: []core.User{
						{Name: "example-host-a", NKey: keyA, HasSeed: true, Kind: core.KindHost, Publish: &host.Publish, Subscribe: &host.Subscribe},
						{Name: "example-dispatch", NKey: keyC, HasSeed: true, Kind: core.KindDispatch, Publish: &dispatch.Publish, Subscribe: &dispatch.Subscribe},
						{Name: "example-auth", NKey: keyAuth, HasSeed: true, Kind: core.KindPermissions,
							Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}}},
					},
					Callout:    authCallout().Core(),
					LoginLevel: level,
					LoginJudge: login.judge,
					Layout:     step,
				}.Render([]string{strings.TrimPrefix(header, "# ")})
				require.NoError(t, err)
				if level != nil || step != natslayout.StepNone {
					named, err := natslayout.WithFileEntry(authConfHolder(t, hub.Name, step, want), []byte(want))
					require.NoError(t, err)
					want = string(named)
				}
				require.Equal(t, want, hub.AuthConf)
			})
		}
	}
}

func authConfHolder(t *testing.T, hub string, step natslayout.Step, authConf string) string {
	t.Helper()
	if step == natslayout.StepNone {
		return hub + "-config"
	}
	name, err := hubfile.ConfigMapName(hub, []byte(authConf))
	require.NoError(t, err)
	return name
}

func TestLoginLevelClusteredHubReachesEachRender(t *testing.T) {
	t.Parallel()
	for name, login := range loginSettings() {
		level := login.level
		for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold} {
			for _, held := range []bool{false, true} {
				t.Run(fmt.Sprintf("level=%s/step=%s/held=%t", name, step, held), func(t *testing.T) {
					t.Parallel()
					var texts []string
					for _, declared := range []string{"$SYS.REQ.USER.AUTH", "$SYS.REQ.USER.AUTH envoy-auth"} {
						args := accountLayoutArgs()
						args.AccountLayout, args.HeldRender, args.LoginLevel, args.LoginJudge = string(step), held, level, login.judge
						args.Users[4].Permissions.Subscribe.Allow = []string{declared}
						hub, err := gcp.ResolveClusteredNatsHub(args)
						require.NoError(t, err)
						got, set, err := core.LoginLevelOf([]byte(hub.AuthConf))
						require.NoError(t, err)
						require.Equal(t, level != nil, set)
						if set {
							require.Equal(t, *level, got)
						}
						entry, err := natslayout.FileEntryOf([]byte(hub.AuthConf))
						if level == nil && step == natslayout.StepNone {
							require.NotContains(t, hub.AuthConf, natslayout.FileEntryKey)
						} else {
							require.NoError(t, err)
							require.True(t, strings.HasPrefix(entry, authConfHolder(t, hub.Name, step, hub.AuthConf)+" "), "%s", entry)
						}
						texts = append(texts, hub.AuthConf)
					}
					require.Equal(t, level != nil || login.judge, texts[0] == texts[1], "with a level or the judge, the two forms of the login user's entry render one file")
				})
			}
		}
	}
}

func TestLoginLevelClusteredHubRollsThePods(t *testing.T) {
	t.Parallel()
	callouts := map[any]string{}
	denies := map[any]bool{}
	for name, login := range loginSettings() {
		args := accountLayoutArgs()
		args.LoginLevel, args.LoginJudge = login.level, login.judge
		annotations := podAnnotations(chartValues(t, runClusteredHub(t, args)))
		callout := annotations[core.AuthCalloutAnnotation]
		require.NotEmpty(t, callout)
		require.NotContains(t, callouts, callout, "levels %s and %s carry one callout annotation", callouts[callout], name)
		callouts[callout] = name
		denies[annotations[core.DenyRenderAnnotation]] = true
	}
	require.Len(t, denies, 1, "a level changes the deny digest")
}

func TestLoginLevelClusteredHubRefusals(t *testing.T) {
	t.Parallel()
	unknown := natslevel.Newest() + 1
	for _, row := range []struct {
		name, input, message string
		edit                 func(*gcp.ClusteredNatsHubArgs)
	}{
		{"a level with no record", "loginLevel", fmt.Sprintf("loginLevel %d: the levels of this release are 0 to %d", unknown, natslevel.Newest()),
			func(a *gcp.ClusteredNatsHubArgs) { a.LoginLevel = &unknown }},
		{"a level with no callout", "loginLevel", "loginLevel 1 needs authCallout", func(a *gcp.ClusteredNatsHubArgs) { a.AuthCallout = nil }},
		{"another user that reaches the request subject", "loginLevel", `users[1] "example-operator" may subscribe to $SYS.REQ.USER.AUTH`,
			func(a *gcp.ClusteredNatsHubArgs) { a.Users[1].Permissions.Subscribe.Deny = nil }},
		{"a second entry of the login user", "users[4]", `users[4] "example-auth": with loginLevel`, func(a *gcp.ClusteredNatsHubArgs) {
			a.Users[4].Permissions.Subscribe.Allow = []string{"$SYS.REQ.USER.AUTH", "_INBOX.>"}
		}},
		{"a numbered queue without a level", "users[4]", "names the queue of login level 1 without loginLevel", func(a *gcp.ClusteredNatsHubArgs) {
			a.LoginLevel = nil
			a.Users[4].Permissions.Subscribe.Allow = []string{"$SYS.REQ.USER.AUTH envoy-auth-1"}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			args := accountLayoutArgs()
			args.LoginLevel = pulumi.IntRef(1)
			_, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err, "the row's base must be accepted for its refusal to mean anything")
			row.edit(args)
			_, err = gcp.ResolveClusteredNatsHub(args)
			requireInputError(t, err, row.input)
			require.ErrorContains(t, err, row.message)
		})
	}

	inputs := clusteredPlainInputs()
	delete(inputs, "tailnet")
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
	inputs["authCallout"] = property.New(property.NewMap(map[string]property.Value{
		"issuer": property.New(calloutIssuer), "xkey": property.New(calloutXKey), "serviceUser": property.New("example-host-a"),
	}))
	inputs["loginLevel"] = property.New(float64(unknown))
	m, _, err := constructClustered(t, inputs, true)
	require.ErrorContains(t, err, fmt.Sprintf("%s example-clustered-hub: loginLevel %d: the levels of this release are 0 to %d", clusteredHubType, unknown, natslevel.Newest()))
	require.Empty(t, m.Types(), "the preview registers nothing")
}
