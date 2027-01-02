package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

func TestTheComponentRendersTheSessionDelivery(t *testing.T) {
	t.Parallel()
	t.Run("the app at each value", func(t *testing.T) {
		unset, err := runDispatch(t, dispatchServiceIdentityArgs(), true)
		require.NoError(t, err)
		require.NotContains(t, appEnv(t, unset), "DISPATCH_SESSION_DELIVERY")
		require.NotContains(t, listenerEnv(t, unset), "ENVOY_DISPATCH_ENDPOINTS")

		args := dispatchServiceIdentityArgs()
		args.SessionDelivery = "listener"
		listener, err := runDispatch(t, args, true)
		require.NoError(t, err)
		requireOnlyTheAppEnvDiffers(t, unset, listener)

		args = dispatchServiceIdentityArgs()
		args.SessionDelivery = "envoy"
		envoy, err := runDispatch(t, args, true)
		require.NoError(t, err)
		require.Equal(t, "envoy", appEnv(t, envoy)["DISPATCH_SESSION_DELIVERY"])
		requireOnlyTheAppEnvDiffers(t, unset, envoy, "DISPATCH_SESSION_DELIVERY")
	})

	t.Run("each role entry and the migrate Job", func(t *testing.T) {
		args := dispatchRoleArgs()
		args.MigrateStep = true
		args.SessionDelivery = "envoy"
		args.NativeFollowers = true
		m := renderDispatchRoles(t, args)
		for pod, env := range map[string]map[string]any{
			roleDispatchName:   dispatchRoleEnv(t, m, roleDispatchName),
			roleDispatchWorker: dispatchRoleEnv(t, m, roleDispatchWorker),
			"the migrate Job":  containerEnv(t, podContainer(t, renderedPodTemplate(m.One(t, dispatchMigrateJobType)), "envoy-dispatch")),
		} {
			require.Equal(t, "envoy", env["DISPATCH_SESSION_DELIVERY"], pod)
			require.Equal(t, "on", env["DISPATCH_NATIVE_FOLLOWERS"], pod)
		}
	})

	t.Run("the native followers need envoy", func(t *testing.T) {
		args := dispatchServiceIdentityArgs()
		args.SessionDelivery = "envoy"
		off, err := runDispatch(t, args, true)
		require.NoError(t, err)
		args = dispatchServiceIdentityArgs()
		args.SessionDelivery = "envoy"
		args.NativeFollowers = true
		on, err := runDispatch(t, args, true)
		require.NoError(t, err)
		require.Equal(t, "on", appEnv(t, on)["DISPATCH_NATIVE_FOLLOWERS"])
		requireOnlyTheAppEnvDiffers(t, off, on, "DISPATCH_NATIVE_FOLLOWERS")

		for _, delivery := range []string{"", "listener"} {
			args := dispatchArgs()
			args.SessionDelivery = delivery
			args.NativeFollowers = true
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, "nativeFollowers")
			require.ErrorContains(t, err, "sessionDelivery")
		}
	})

	t.Run("the listener's endpoints", func(t *testing.T) {
		args := dispatchServiceIdentityArgs()
		args.DispatchEndpoints = true
		m, err := runDispatch(t, args, true)
		require.NoError(t, err)
		require.Equal(t, "on", listenerEnv(t, m)["ENVOY_DISPATCH_ENDPOINTS"])
		require.NotContains(t, appEnv(t, m), "ENVOY_DISPATCH_ENDPOINTS")

		args = dispatchArgs()
		args.DispatchEndpoints = true
		_, err = gcp.ResolveDispatch(args)
		requireInputError(t, err, "dispatchEndpoints")
		require.ErrorContains(t, err, "needs natsAudience")
	})

	t.Run("refuses another value", func(t *testing.T) {
		args := dispatchArgs()
		args.SessionDelivery = "service"
		_, err := gcp.ResolveDispatch(args)
		requireInputError(t, err, "sessionDelivery")
		require.ErrorContains(t, err, "must be listener or envoy")
	})
}
