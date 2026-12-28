package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTheComponentRendersTheRoleDelivery(t *testing.T) {
	t.Parallel()
	const variable = "DISPATCH_ROLE_DELIVERY"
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

			args = mode.args()
			args.RoleDelivery = "service"
			service, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, "service", appEnv(t, service)[variable])
			requireOnlyTheAppEnvDiffers(t, unset, service, variable)

			for _, refused := range []string{"Service", "service ", "on"} {
				args = mode.args()
				args.RoleDelivery = refused
				_, err = runDispatch(t, args, true)
				requireInputError(t, err, "roleDelivery")
				require.ErrorContains(t, err, "must be listener or service")
			}
		})
	}
}
