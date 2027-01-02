package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

const (
	dispatchRoleGroup           = "access-dispatch-{role}@example.com"
	dispatchRolePrincipalPrefix = "wp-"
)

var dispatchRoleFrontPods = map[string]string{"app": "dispatch-front", "theorem.dev/front": "dispatch"}

func dispatchRoleFrontArgs(base func() *gcp.DispatchArgs, mode string) *gcp.DispatchArgs {
	args := base()
	args.RoleFront, args.RoleGroup, args.RolePrincipalPrefix = mode, dispatchRoleGroup, dispatchRolePrincipalPrefix
	args.RoleFrontPods = dispatchRoleFrontPods
	return args
}

func dispatchEveryEntranceArgs() *gcp.DispatchArgs {
	args := dispatchEntranceArgs()
	args.AllowedNamespaces = []string{"envoy", "legion"}
	return args
}

func roleFrontRule(namespace string) map[string]any {
	pods := map[string]any{}
	for key, value := range dispatchRoleFrontPods {
		pods[key] = value
	}
	return map[string]any{
		"from": []any{map[string]any{
			"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": namespace}},
			"podSelector":       map[string]any{"matchLabels": pods},
		}},
		"ports": []any{map[string]any{"port": float64(8766)}},
	}
}

// TestTheRoleFrontSettingsRenderOnTheAppAlone: roleFront, roleGroup and rolePrincipalPrefix render
// DISPATCH_ROLE_FRONT, DISPATCH_ROLE_GROUP and DISPATCH_ROLE_PRINCIPAL_PREFIX on the app, each only
// when given; with the front off nothing else changes.
func TestTheRoleFrontSettingsRenderOnTheAppAlone(t *testing.T) {
	t.Parallel()
	names := []string{"DISPATCH_ROLE_FRONT", "DISPATCH_ROLE_GROUP", "DISPATCH_ROLE_PRINCIPAL_PREFIX"}
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			unset, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			for _, name := range names {
				require.NotContains(t, appEnv(t, unset), name)
			}
			args := mode.args()
			args.RoleFront, args.RoleGroup, args.RolePrincipalPrefix = "off", dispatchRoleGroup, dispatchRolePrincipalPrefix
			off, err := runDispatch(t, args, true)
			require.NoError(t, err)
			env := appEnv(t, off)
			require.Equal(t, "off", env["DISPATCH_ROLE_FRONT"])
			require.Equal(t, dispatchRoleGroup, env["DISPATCH_ROLE_GROUP"])
			require.Equal(t, dispatchRolePrincipalPrefix, env["DISPATCH_ROLE_PRINCIPAL_PREFIX"])
			requireOnlyTheAppEnvDiffers(t, unset, off, names...)
		})
	}
}

// TestUnderEnforceTheAppAdmitsOnlyTheRoleFront: with roleFront enforce, the app's NetworkPolicy has
// one rule, which admits to 8766 only the pods roleFrontPods selects in the namespace
// roleFrontNamespace names, else Dispatch's own: no allowed namespace, load balancer range or tailnet
// front door reaches Dispatch past the front and sets x-theorem-roles itself. With the front off,
// roleFrontPods adds the front beside the other entrances. Control: the same stack with the front
// unset admits the three other entrances.
func TestUnderEnforceTheAppAdmitsOnlyTheRoleFront(t *testing.T) {
	t.Parallel()
	unset, err := runDispatch(t, dispatchEveryEntranceArgs(), true)
	require.NoError(t, err)
	others := policyIngressRules(t, unset, "example-dispatch", 3)

	enforce, err := runDispatch(t, dispatchRoleFrontArgs(dispatchEveryEntranceArgs, "enforce"), true)
	require.NoError(t, err)
	require.Equal(t, "enforce", appEnv(t, enforce)["DISPATCH_ROLE_FRONT"])
	require.Equal(t, []any{roleFrontRule("dispatch")}, policyIngressRules(t, enforce, "example-dispatch", 1))

	elsewhere := dispatchRoleFrontArgs(dispatchEveryEntranceArgs, "enforce")
	elsewhere.RoleFrontNamespace = "front"
	m, err := runDispatch(t, elsewhere, true)
	require.NoError(t, err)
	require.Equal(t, []any{roleFrontRule("front")}, policyIngressRules(t, m, "example-dispatch", 1))

	off, err := runDispatch(t, dispatchRoleFrontArgs(dispatchEveryEntranceArgs, "off"), true)
	require.NoError(t, err)
	require.Equal(t, append(others, roleFrontRule("dispatch")), policyIngressRules(t, off, "example-dispatch", 4))
}

func TestTheRoleFrontInputsAreCheckedAsDispatchChecksTheSettings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, input, words string
		edit               func(*gcp.DispatchArgs)
	}{
		{"enforce without the front's pods", "roleFrontPods", "roleFront enforce needs roleFrontPods", func(a *gcp.DispatchArgs) { a.RoleFrontPods = nil }},
		{"a mode Dispatch does not know", "roleFront", "", func(a *gcp.DispatchArgs) { a.RoleFront = "Enforce" }},
		{"enforce without a group form", "roleGroup", "", func(a *gcp.DispatchArgs) { a.RoleGroup = "" }},
		{"a group form without its role", "roleGroup", "", func(a *gcp.DispatchArgs) { a.RoleGroup = "access-dispatch@example.com" }},
		{"enforce without a principal prefix", "rolePrincipalPrefix", "", func(a *gcp.DispatchArgs) { a.RolePrincipalPrefix = "" }},
		{"a namespace that is no DNS label", "roleFrontNamespace", "must be a DNS label", func(a *gcp.DispatchArgs) { a.RoleFrontNamespace = "Front" }},
		{"a namespace without pods", "roleFrontNamespace", "needs roleFrontPods", func(a *gcp.DispatchArgs) {
			a.RoleFront, a.RoleFrontPods, a.RoleFrontNamespace = "off", nil, "front"
		}},
		{"a label value with a space", "roleFrontPods", "must be a Kubernetes label", func(a *gcp.DispatchArgs) { a.RoleFrontPods = map[string]string{"app": "dispatch front"} }},
		{"an empty label value", "roleFrontPods", "must be a Kubernetes label", func(a *gcp.DispatchArgs) { a.RoleFrontPods = map[string]string{"app": ""} }},
		{"a label key with an empty prefix", "roleFrontPods", "DNS subdomain", func(a *gcp.DispatchArgs) { a.RoleFrontPods = map[string]string{"/app": "front"} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchRoleFrontArgs(dispatchArgs, "enforce")
			row.edit(args)
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, row.input)
			if row.words != "" {
				require.ErrorContains(t, err, row.words)
			}
		})
	}
	_, err := gcp.ResolveDispatch(dispatchRoleFrontArgs(dispatchArgs, "enforce"))
	require.NoError(t, err, "control: the whole set of inputs resolves")
}
