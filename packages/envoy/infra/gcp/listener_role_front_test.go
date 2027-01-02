package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	exampleListenerRoleGroup       = "access-listener-{role}@example.com"
	exampleListenerPrincipalPrefix = "wp-"
)

var listenerRoleFrontSettings = []string{"ENVOY_ROLE_FRONT", "ENVOY_ROLE_GROUP", "ENVOY_ROLE_PRINCIPAL_PREFIX"}

func TestDispatchRendersTheListenersRoleFrontOnlyWhenItsInputsAreGiven(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	unset := listenerEnv(t, m)
	for _, name := range listenerRoleFrontSettings {
		require.NotContains(t, unset, name, "without its inputs the listener reads no role front setting")
	}

	args := dispatchArgs()
	args.ListenerRoleFront, args.ListenerRoleGroup, args.ListenerRolePrincipalPrefix = "enforce", exampleListenerRoleGroup, exampleListenerPrincipalPrefix
	setListenerIDToken(args)
	args.RoleFrontPods = map[string]string{"app": "envoy-listener-front"}
	m, err = runDispatch(t, args, true)
	require.NoError(t, err)
	env := listenerEnv(t, m)
	require.Equal(t, "enforce", env["ENVOY_ROLE_FRONT"])
	require.Equal(t, exampleListenerRoleGroup, env["ENVOY_ROLE_GROUP"])
	require.Equal(t, exampleListenerPrincipalPrefix, env["ENVOY_ROLE_PRINCIPAL_PREFIX"])
	require.Equal(t, exampleListenerIDTokenAudience, env["ENVOY_OIDC_GOOGLE_AUDIENCE"], "under enforce the listener verifies Dispatch's minted token on the Google pair")
	require.Equal(t, exampleListenerIDTokenAccount, env["ENVOY_OIDC_GOOGLE_ACCOUNTS"])
	for _, name := range listenerRoleFrontSettings {
		require.NotContains(t, appEnv(t, m), name, "the role front is the listener's setting alone")
	}

	for _, tc := range []struct {
		name, input, refusal string
		edit                 func(*gcp.DispatchArgs)
	}{
		{"enforce with no group form", "listenerRoleGroup", "listenerRoleGroup is required when listenerRoleFront is enforce", func(a *gcp.DispatchArgs) {
			a.ListenerRoleFront, a.ListenerRolePrincipalPrefix = "enforce", exampleListenerPrincipalPrefix
		}},
		{"enforce with no principal prefix", "listenerRolePrincipalPrefix", "listenerRolePrincipalPrefix is required when listenerRoleFront is enforce", func(a *gcp.DispatchArgs) {
			a.ListenerRoleFront, a.ListenerRoleGroup = "enforce", exampleListenerRoleGroup
		}},
		{"a mode that is neither off nor enforce", "listenerRoleFront", "listenerRoleFront must be off or enforce", func(a *gcp.DispatchArgs) {
			a.ListenerRoleFront, a.ListenerRoleGroup, a.ListenerRolePrincipalPrefix = "on", exampleListenerRoleGroup, exampleListenerPrincipalPrefix
		}},
		{"a group form with no role place", "listenerRoleGroup", "listenerRoleGroup must be one lowercase group address", func(a *gcp.DispatchArgs) {
			a.ListenerRoleGroup = "access-listener-dispatch@example.com"
		}},
		{"a principal prefix with a capital", "listenerRolePrincipalPrefix", "listenerRolePrincipalPrefix must be the lowercase start", func(a *gcp.DispatchArgs) {
			a.ListenerRolePrincipalPrefix = "WP-"
		}},
		{"enforce with no minted identity", "listenerRoleFront", "listenerRoleFront enforce needs listenerIdTokenAccount and listenerIdTokenAudience", func(a *gcp.DispatchArgs) {
			a.ListenerRoleFront, a.ListenerRoleGroup, a.ListenerRolePrincipalPrefix = "enforce", exampleListenerRoleGroup, exampleListenerPrincipalPrefix
		}},
		{"enforce with no front pods", "roleFrontPods", "roleFrontPods is required when listenerRoleFront is enforce", func(a *gcp.DispatchArgs) {
			a.ListenerRoleFront, a.ListenerRoleGroup, a.ListenerRolePrincipalPrefix = "enforce", exampleListenerRoleGroup, exampleListenerPrincipalPrefix
			setListenerIDToken(a)
		}},
		{"a front namespace with no pods", "roleFrontNamespace", "roleFrontNamespace needs roleFrontPods", func(a *gcp.DispatchArgs) { a.RoleFrontNamespace = "envoy-front" }},
		{"a front label that is no label", "roleFrontPods", "must be a Kubernetes label", func(a *gcp.DispatchArgs) { a.RoleFrontPods = map[string]string{"app": "front door"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := dispatchArgs()
			tc.edit(args)
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, tc.input)
			require.ErrorContains(t, err, tc.refusal)
		})
	}
}

func dispatchBehindFront(a *gcp.DispatchArgs, mode string) *gcp.DispatchArgs {
	a.ListenerRoleFront, a.ListenerRoleGroup, a.ListenerRolePrincipalPrefix = mode, exampleListenerRoleGroup, exampleListenerPrincipalPrefix
	setListenerIDToken(a)
	a.RoleFrontNamespace, a.RoleFrontPods = "envoy-front", map[string]string{"app": "envoy-listener-front"}
	return a
}

func dispatchListenerIngress(t *testing.T, m *pulumitest.Mocks) []any {
	t.Helper()
	rules, _ := m.Named(t, networkPolicyType, "example-dispatch-listener").Inputs.Mappable()["spec"].(map[string]any)["ingress"].([]any)
	return rules
}

func TestDispatchListenerAdmitsTheRoleFrontAloneOnceTheFrontsPodsAreGiven(t *testing.T) {
	t.Parallel()
	front := []any{frontRule(exampleFrontPeer)}
	inDispatchNamespace := map[string]any{
		"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "dispatch"}},
		"podSelector":       exampleFrontPeer["podSelector"],
	}
	for _, tc := range []struct {
		name string
		edit func(*gcp.DispatchArgs)
		want []any
	}{
		{"off with pods", func(a *gcp.DispatchArgs) { a.ListenerRoleFront = "off" }, front},
		{"unset with pods", func(a *gcp.DispatchArgs) { a.ListenerRoleFront = "" }, front},
		{"enforce with pods", func(*gcp.DispatchArgs) {}, front},
		{"off with pods in Dispatch's namespace", func(a *gcp.DispatchArgs) { a.ListenerRoleFront, a.RoleFrontNamespace = "off", "" }, []any{frontRule(inDispatchNamespace)}},
		{"off without pods", func(a *gcp.DispatchArgs) {
			a.ListenerRoleFront, a.RoleFrontNamespace, a.RoleFrontPods = "off", "", nil
		}, []any{podRule(9020, map[string]any{"app": "example-dispatch"})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := dispatchBehindFront(dispatchArgs(), "enforce")
			tc.edit(args)
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, tc.want, dispatchListenerIngress(t, m), "the listener's pod serves its API on its one port, which no peer but the front reaches once the front's pods are given")
		})
	}
}

func TestDispatchUnderAnEnforcingRoleFrontReachesItsListenerThroughTheFrontAlone(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchBehindFront(dispatchArgs(), "enforce"), true)
	require.NoError(t, err)
	app := appEnv(t, m)
	require.Equal(t, exampleListenerIDTokenAccount, app["ENVOY_ACCOUNT_ID_TOKEN_ACCOUNT"], "the front admits Dispatch on its minted Google identity token")
	require.Equal(t, exampleListenerIDTokenAudience, app["ENVOY_ACCOUNT_ID_TOKEN_AUDIENCE"])
	require.NotContains(t, app, "ENVOY_ACCOUNT_TOKEN_FILE")
	require.Equal(t, []any{frontRule(exampleFrontPeer)}, dispatchListenerIngress(t, m), "the app's own pods reach the listener only through the front")
}

func TestClusteredNatsHubRendersItsListenersRoleFrontOnlyWhenItsInputsAreGiven(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	ownListener(args)
	unset := containerEnv(t, podContainer(t, deploymentPodTemplate(t, runClusteredHub(t, args), clusteredListenerName), "listener"))
	for _, name := range listenerRoleFrontSettings {
		require.NotContains(t, unset, name, "without its inputs the listener reads no role front setting")
	}

	args = clusteredArgs()
	l := ownListener(args)
	l.RoleFront, l.RoleGroup, l.RolePrincipalPrefix = "enforce", exampleListenerRoleGroup, exampleListenerPrincipalPrefix
	l.RoleFrontPods = map[string]string{"app": "envoy-listener-front"}
	env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, runClusteredHub(t, args), clusteredListenerName), "listener"))
	require.Equal(t, "enforce", env["ENVOY_ROLE_FRONT"])
	require.Equal(t, exampleListenerRoleGroup, env["ENVOY_ROLE_GROUP"])
	require.Equal(t, exampleListenerPrincipalPrefix, env["ENVOY_ROLE_PRINCIPAL_PREFIX"])
	require.Empty(t, listenerCredentialProblem(env, clusteredListenerAccount), "the role front leaves the listener's own account settings as they are")

	for _, tc := range []struct {
		name, input, refusal string
		edit                 func(*gcp.ClusteredNatsHubArgs)
	}{
		{"a role front on a tailnet listener with no client namespace", "tailnet.listener.roleFront",
			"tailnet.listener.roleFront is given on a tailnet.listener with no clientNamespaces", func(a *gcp.ClusteredNatsHubArgs) {
				listener(a).RoleFront = "enforce"
			}},
		{"a principal prefix on a tailnet listener with no client namespace", "tailnet.listener.rolePrincipalPrefix",
			"tailnet.listener.rolePrincipalPrefix is given on a tailnet.listener with no clientNamespaces", func(a *gcp.ClusteredNatsHubArgs) {
				listener(a).RolePrincipalPrefix = exampleListenerPrincipalPrefix
			}},
		{"enforce with no group form", "listener.roleGroup", "listener.roleGroup is required when listener.roleFront is enforce", func(a *gcp.ClusteredNatsHubArgs) {
			l := ownListener(a)
			l.RoleFront, l.RolePrincipalPrefix = "enforce", exampleListenerPrincipalPrefix
		}},
		{"enforce with no principal prefix", "listener.rolePrincipalPrefix", "listener.rolePrincipalPrefix is required when listener.roleFront is enforce", func(a *gcp.ClusteredNatsHubArgs) {
			l := ownListener(a)
			l.RoleFront, l.RoleGroup = "enforce", exampleListenerRoleGroup
		}},
		{"a mode that is neither off nor enforce", "listener.roleFront", "listener.roleFront must be off or enforce", func(a *gcp.ClusteredNatsHubArgs) {
			l := ownListener(a)
			l.RoleFront, l.RoleGroup, l.RolePrincipalPrefix = "on", exampleListenerRoleGroup, exampleListenerPrincipalPrefix
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := clusteredArgs()
			tc.edit(args)
			_, err := gcp.ResolveClusteredNatsHub(args)
			requireInputError(t, err, tc.input)
			require.ErrorContains(t, err, tc.refusal)
		})
	}
}
