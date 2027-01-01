package core_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natslevel"
)

func nativeRenderInput() core.Authorization {
	return core.Authorization{
		Users:   []core.User{authService()},
		Callout: &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
		Layout:  natslayout.StepNative,
	}
}

func TestTheNativeLayoutRendersItsGolden(t *testing.T) {
	t.Parallel()
	const name = "authorization-native.golden"
	text := renderedStep(t, nativeRenderInput())
	if *updateStepGoldens {
		require.NoError(t, os.WriteFile(filepath.Join("testdata", name), []byte(text), 0o644))
	}
	requireSameText(t, golden(t, name), text)
	accounts := renderedAccounts(t, text)
	require.NotContains(t, accounts, "$G")
	require.NotContains(t, accounts, "$SYS")
	for name, account := range accounts {
		require.Zero(t, account.users, "%s holds a user of the file", name)
	}
	parsed, err := conf.Parse(text)
	require.NoError(t, err)
	authorization := parsed["authorization"].(map[string]any)
	require.Len(t, authorization["users"], 1, "the auth service's user alone")
	require.NotContains(t, authorization["auth_callout"], "account", "without the entry, nats-server asks the auth service in $G")
	require.Contains(t, text, `server_tags: ["envoy-layout-native"]`+"\n")
	require.NotContains(t, text, "no_auth_user")
	require.NotContains(t, text, "allow_responses")

	l := declaredStep(t, natslayout.StepNative, productionInputs(t, nil))
	requireImportsAreDeclared(t, l, text)
	for name, raw := range parsed["accounts"].(map[string]any) {
		imports, _ := raw.(map[string]any)["imports"].([]any)
		for _, i := range imports {
			entry := i.(map[string]any)
			service, _ := entry["service"].(map[string]any)
			subject, _ := service["subject"].(string)
			_, written := entry["share"]
			require.Equal(t, strings.HasPrefix(subject, "$JS.API."), written, "%s's import %v", name, entry)
			require.Equal(t, written, entry["share"] == true, "%s's import %v", name, entry)
		}
	}
}

func TestTheNativeRenderIsTheUnverifiedRender(t *testing.T) {
	t.Parallel()
	a := nativeRenderInput()
	requireSameText(t, unverifiedRender(t, a, declaredStep(t, natslayout.StepNative, productionInputs(t, nil))), renderedStep(t, a))
}

func TestTheNativeRenderTakesTheAuthServicesUserAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, input, msg string
		change           func(a *core.Authorization)
	}{
		{"another-user", "accountLayout", `"example-daemon" is a user of the file`, func(a *core.Authorization) {
			daemon := core.DaemonPermissions()
			a.Users = append(a.Users, core.User{Name: "example-daemon", NKey: "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF", Publish: &daemon.Publish, Subscribe: &daemon.Subscribe, HasSeed: true})
		}},
		{"a-wider-right", "accountLayout", "notifications.>", func(a *core.Authorization) {
			a.Users[0].Publish = &core.Rules{Allow: []string{"$SYS._INBOX.>", "notifications.>"}}
		}},
		{"an-edge-machine", "accountLayoutEdgeMachines", "native", func(a *core.Authorization) { a.EdgeMachines = []string{stepEdgeMachine} }},
		{"no-callout", "accountLayout", "needs authCallout", func(a *core.Authorization) { a.Callout = nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := nativeRenderInput()
			row.change(&a)
			text, err := a.Render(hubHeader)
			require.Empty(t, text)
			requireInputError(t, err, row.input, row.msg)
		})
	}
}

func TestTheNativeFileSaysItsLoginLevel(t *testing.T) {
	t.Parallel()
	for level := range natslevel.Newest() + 1 {
		t.Run(strconv.Itoa(level), func(t *testing.T) {
			t.Parallel()
			a := nativeRenderInput()
			a.LoginLevel = &level
			text, err := a.Render(nil)
			require.NoError(t, err)
			got, set, err := core.LoginLevelOf([]byte(text))
			require.NoError(t, err)
			require.True(t, set)
			require.Equal(t, level, got)
		})
	}
}
