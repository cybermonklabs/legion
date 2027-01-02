package gcp_test

import (
	"strings"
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

// TestUnderEnforceTheAppAdmitsOnlyTheRoleFront checks that the app's NetworkPolicy admits only the
// front's pods on port 8766, in the configured namespace or Dispatch's own by default. The unset
// and off controls keep the namespace rule and the tailnet or load balancer rule on each stack.
func TestUnderEnforceTheAppAdmitsOnlyTheRoleFront(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		base func() *gcp.DispatchArgs
	}{
		{"tailnet front door", dispatchFrontDoorPublicOriginArgs},
		{"load balancer ranges", dispatchEntranceArgs},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := func() *gcp.DispatchArgs {
				args := row.base()
				args.AllowedNamespaces = []string{"envoy", "legion"}
				return args
			}
			unset, err := runDispatch(t, base(), true)
			require.NoError(t, err)
			others := policyIngressRules(t, unset, "example-dispatch", 2)

			enforce, err := runDispatch(t, dispatchRoleFrontArgs(base, "enforce"), true)
			require.NoError(t, err)
			require.Equal(t, "enforce", appEnv(t, enforce)["DISPATCH_ROLE_FRONT"])
			require.Equal(t, []any{roleFrontRule("dispatch")}, policyIngressRules(t, enforce, "example-dispatch", 1))

			elsewhere := dispatchRoleFrontArgs(base, "enforce")
			elsewhere.RoleFrontNamespace = "front"
			m, err := runDispatch(t, elsewhere, true)
			require.NoError(t, err)
			require.Equal(t, []any{roleFrontRule("front")}, policyIngressRules(t, m, "example-dispatch", 1))

			off, err := runDispatch(t, dispatchRoleFrontArgs(base, "off"), true)
			require.NoError(t, err)
			require.Equal(t, append(others, roleFrontRule("dispatch")), policyIngressRules(t, off, "example-dispatch", 3))
		})
	}
}

// TestTheRoleFrontInputsAreCheckedAsDispatchChecksTheSettings checks input refusals and accepts
// valid inputs. Admin group names can exceed the storage rule only with the front off.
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

	for _, group := range []string{"access+{role}@example.com", strings.Repeat("a", 48) + "-{role}@example.com"} {
		t.Run(group, func(t *testing.T) {
			args := dispatchRoleFrontArgs(dispatchArgs, "enforce")
			args.RoleGroup = group
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, "roleGroup")
			require.ErrorContains(t, err, "admin")

			args.RoleFront = "off"
			_, err = gcp.ResolveDispatch(args)
			require.NoError(t, err)
		})
	}
	boundary := dispatchRoleFrontArgs(dispatchArgs, "enforce")
	boundary.RoleGroup = strings.Repeat("a", 47) + "-{role}@example.com"
	_, err = gcp.ResolveDispatch(boundary)
	require.NoError(t, err, "the stored admin group name is exactly 63 characters")
}

// TestTheRoleFrontProvidesSandboxIngressUnderEnforce checks a render with only roleFrontPods
// supplying ingress. Both modes refuse when neither input supplies ingress.
func TestTheRoleFrontProvidesSandboxIngressUnderEnforce(t *testing.T) {
	t.Parallel()
	args := dispatchRoleFrontArgs(dispatchSandboxArgs, " enforce ")
	args.AllowedNamespaces = nil
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, []any{roleFrontRule("dispatch")}, policyIngressRules(t, m, args.Hostname, 1))

	args.RoleFrontPods = nil
	_, err = gcp.ResolveDispatch(args)
	requireInputError(t, err, "roleFrontPods")

	args.RoleFront, args.RoleFrontPods = "off", dispatchRoleFrontPods
	_, err = gcp.ResolveDispatch(args)
	requireInputError(t, err, "allowedNamespaces")

	args.RoleFrontPods = nil
	_, err = gcp.ResolveDispatch(args)
	requireInputError(t, err, "allowedNamespaces")
}

// TestEnforcedRoleFrontRejectsSelectorsMatchingItsOwnPods checks that same-namespace selectors
// matching a rendered workload are refused. Controls cover off mode, another namespace and a
// selector with an extra label absent from the workload.
func TestEnforcedRoleFrontRejectsSelectorsMatchingItsOwnPods(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, workload, namespace string
		labels                    map[string]string
		base                      func() *gcp.DispatchArgs
	}{
		{"app", "example-dispatch", "", map[string]string{"app": "example-dispatch"}, dispatchArgs},
		{"listener", "example-dispatch-listener", "dispatch", map[string]string{"app": "example-dispatch-listener"}, dispatchArgs},
		{"tailnet", "example-dispatch-tailnet", "", map[string]string{"app": "example-dispatch-tailnet"}, dispatchArgs},
		{"worker role", roleDispatchWorker, "", map[string]string{"app": roleDispatchWorker}, dispatchRoleArgs},
		{"merge window", "example-dispatch-merge-window", "", map[string]string{"app": "example-dispatch-merge-window"}, func() *gcp.DispatchArgs {
			args := dispatchArgs()
			args.MergeWindowImage = dispatchMergeWindowImage
			return args
		}},
		{"migration", "migrate-example-dispatch", "", map[string]string{"dispatch-migrate": "example-dispatch"}, func() *gcp.DispatchArgs {
			args := dispatchArgs()
			args.MigrateStep = true
			return args
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchRoleFrontArgs(row.base, "enforce")
			args.RoleFrontPods, args.RoleFrontNamespace = row.labels, row.namespace
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, "roleFrontPods")
			require.ErrorContains(t, err, row.workload)

			args.RoleFront = "off"
			_, err = gcp.ResolveDispatch(args)
			require.NoError(t, err)

			args.RoleFront, args.RoleFrontNamespace = "enforce", "front"
			_, err = gcp.ResolveDispatch(args)
			require.NoError(t, err)
		})
	}
	control := dispatchRoleFrontArgs(dispatchArgs, "enforce")
	control.RoleFrontPods = map[string]string{"app": "example-dispatch", "theorem.dev/front": "dispatch"}
	_, err := gcp.ResolveDispatch(control)
	require.NoError(t, err)
}

// TestTheEnforcedAppDeploymentDependsOnItsNetworkPolicy checks the dependency on the app's
// NetworkPolicy in the Pulumi registration. The off control and companion Deployments omit it.
func TestTheEnforcedAppDeploymentDependsOnItsNetworkPolicy(t *testing.T) {
	t.Parallel()
	for _, base := range []func() *gcp.DispatchArgs{dispatchArgs, dispatchRoleArgs} {
		for _, mode := range []string{"enforce", "off"} {
			args := dispatchRoleFrontArgs(base, mode)
			t.Run(args.Hostname+"/"+mode, func(t *testing.T) {
				m, err := runDispatchNamed(t, args.Hostname, args, true)
				require.NoError(t, err)
				policyURN := "urn:pulumi:s::p::" + dispatchType + "$kubernetes:networking.k8s.io/v1:NetworkPolicy::" + args.Hostname
				app := m.Named(t, deploymentType, args.Hostname)
				require.NotNil(t, app.RPC)
				if mode == "enforce" {
					require.Contains(t, app.RPC.GetDependencies(), policyURN)
				} else {
					require.NotContains(t, app.RPC.GetDependencies(), policyURN)
				}
				for _, suffix := range []string{"-listener", "-tailnet"} {
					companion := m.Named(t, deploymentType, args.Hostname+suffix)
					require.NotContains(t, companion.RPC.GetDependencies(), policyURN)
				}
			})
		}
	}
}
