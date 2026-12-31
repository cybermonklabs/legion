package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
)

func TestTheComponentRendersTheRoleDelivery(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			unset, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			require.NotContains(t, appEnv(t, unset), "DISPATCH_ROLE_DELIVERY")

			args := mode.args()
			args.RoleDelivery = "listener"
			listener, err := runDispatch(t, args, true)
			require.NoError(t, err)
			requireOnlyTheAppEnvDiffers(t, unset, listener)

			args = mode.args()
			args.RoleDelivery = "service"
			service, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, "service", appEnv(t, service)["DISPATCH_ROLE_DELIVERY"])
			requireOnlyTheAppEnvDiffers(t, unset, service, "DISPATCH_ROLE_DELIVERY")
		})
	}

	t.Run("each role entry and the migrate Job", func(t *testing.T) {
		args := dispatchRoleArgs()
		args.MigrateStep = true
		args.OwnReplyInbox = true
		args.RoleDelivery = "service"
		m := renderDispatchRoles(t, args)
		for pod, env := range map[string]map[string]any{
			roleDispatchName:   dispatchRoleEnv(t, m, roleDispatchName),
			roleDispatchWorker: dispatchRoleEnv(t, m, roleDispatchWorker),
			"the migrate Job":  containerEnv(t, podContainer(t, renderedPodTemplate(m.One(t, dispatchMigrateJobType)), "envoy-dispatch")),
		} {
			require.Equal(t, "service", env["DISPATCH_ROLE_DELIVERY"], pod)
			require.Equal(t, roleDispatchName, env["ENVOY_MACHINE_ID"], pod)
		}
	})

	for _, value := range []string{"Service", " service", "envoy"} {
		t.Run("refuses "+value, func(t *testing.T) {
			args := dispatchArgs()
			args.RoleDelivery = value
			_, err := gcp.ResolveDispatch(args)
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, "roleDelivery", refused.Input)
			require.ErrorContains(t, err, "must be listener or service")
		})
	}
}
