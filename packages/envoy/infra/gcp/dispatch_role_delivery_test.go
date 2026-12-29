package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

func TestTheComponentRendersTheRoleDelivery(t *testing.T) {
	t.Parallel()
	const variable = "DISPATCH_ROLE_DELIVERY"
	readyForService := func(args *gcp.DispatchArgs) *gcp.DispatchArgs {
		args.NatsSeedSecret, args.NatsAudience, args.OwnReplyInbox = nil, dispatchNatsAudience, true
		return args
	}
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			unset, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			if mode.defaults {
				requirePodGolden(t, unset, "example-dispatch", "dispatch-pod.golden")
			}
			require.NotContains(t, appEnv(t, unset), variable)

			args := mode.args()
			args.RoleDelivery = "listener"
			listener, err := runDispatch(t, args, true)
			require.NoError(t, err)
			requireOnlyTheAppEnvDiffers(t, unset, listener)

			ready, err := runDispatch(t, readyForService(mode.args()), true)
			require.NoError(t, err)
			args = readyForService(mode.args())
			args.RoleDelivery = "service"
			service, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, "service", appEnv(t, service)[variable])
			requireOnlyTheAppEnvDiffers(t, ready, service, variable)

			for _, refused := range []struct {
				change func(*gcp.DispatchArgs)
				want   string
			}{
				{func(a *gcp.DispatchArgs) { a.RoleDelivery = "Service" }, "must be listener or service"},
				{func(a *gcp.DispatchArgs) { a.RoleDelivery = "service " }, "must be listener or service"},
				{func(a *gcp.DispatchArgs) { a.NatsAudience, a.NatsSeedSecret = "", mode.args().NatsSeedSecret }, "needs natsAudience"},
				{func(a *gcp.DispatchArgs) { a.OwnReplyInbox = false }, "needs ownReplyInbox"},
			} {
				args = readyForService(mode.args())
				args.RoleDelivery = "service"
				refused.change(args)
				_, err = runDispatch(t, args, true)
				requireInputError(t, err, "roleDelivery")
				require.ErrorContains(t, err, refused.want)
			}
		})
	}
	t.Run("each role's Deployment and the migrate Job", func(t *testing.T) {
		args := readyForService(dispatchRoleArgs())
		args.MigrateStep, args.RoleDelivery = true, "service"
		m := renderDispatchRoles(t, args)
		job := podContainer(t, renderedPodTemplate(m.One(t, dispatchMigrateJobType)), "envoy-dispatch")
		environments := map[string]map[string]any{"the migrate Job": containerEnv(t, job)}
		for _, entry := range args.Roles {
			environments[entry.Name] = dispatchRoleEnv(t, m, entry.Name)
		}
		for name, env := range environments {
			require.Equal(t, "service", env[variable], name)
			require.Equal(t, args.Hostname, env["ENVOY_MACHINE_ID"], name)
		}
	})
}
