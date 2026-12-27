package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/bus"
)

func TestDispatchListenerRendersDispatchRoleAndOptionalRoleControlCutover(t *testing.T) {
	t.Parallel()
	modes := []struct {
		name string
		args func() *gcp.DispatchArgs
	}{
		{"seed mode (tailnet with sign-in)", dispatchArgs},
		{"token mode (service identity)", dispatchServiceIdentityArgs},
		{"seed mode (tailnet without sign-in)", dispatchTailnetWithoutSignInArgs},
		{"seed mode (sandbox)", dispatchSandboxArgs},
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			unset, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			listener := listenerEnv(t, unset)
			app := appEnv(t, unset)
			require.Equal(t, bus.ListenerRoleDispatch, listener[bus.ListenerRoleEnvVar])
			require.NotContains(t, listener, bus.RoleControlCutoverEnvVar)
			require.NotContains(t, app, bus.ListenerRoleEnvVar)
			require.NotContains(t, app, bus.RoleControlCutoverEnvVar)

			args := mode.args()
			args.RoleControlCutover = true
			enabled, err := runDispatch(t, args, true)
			require.NoError(t, err)
			listener = listenerEnv(t, enabled)
			app = appEnv(t, enabled)
			require.Equal(t, bus.ListenerRoleDispatch, listener[bus.ListenerRoleEnvVar])
			require.Equal(t, "true", listener[bus.RoleControlCutoverEnvVar])
			require.NotContains(t, app, bus.RoleControlCutoverEnvVar)
		})
	}
}
