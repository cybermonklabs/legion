package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestDispatchRendersItsMachineIdentityAndOptionalInboxPrefix(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			defaults, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			require.Equal(t, "example-dispatch", appEnv(t, defaults)["ENVOY_MACHINE_ID"])
			require.NotContains(t, appEnv(t, defaults), "DISPATCH_INBOX_PREFIX")
			args := mode.args()
			args.InboxPrefix = "_INBOX_envoy.dispatch.example-dispatch"
			rendered, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, args.InboxPrefix, appEnv(t, rendered)["DISPATCH_INBOX_PREFIX"])
			require.Equal(t, "example-dispatch", appEnv(t, rendered)["ENVOY_MACHINE_ID"])
			require.NotContains(t, listenerEnv(t, rendered), "DISPATCH_INBOX_PREFIX")
		})
	}
}

func TestDispatchRefusesAnInboxOutsideItsGrantBeforeRegistering(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"_INBOX", "_INBOX_envoy.dispatch.other", "_INBOX_envoy.dispatch.example-dispatch.", "_INBOX_envoy.dispatch.*"} {
		args := dispatchArgs()
		args.InboxPrefix = prefix
		rendered, err := runDispatch(t, args, true)
		require.ErrorContains(t, err, "inboxPrefix")
		require.ErrorContains(t, err, "hostname")
		require.ElementsMatch(t, []string{gcpProviderType, randomProviderType, tailscaleProviderType}, rendered.Types())
	}
	args := &gcp.DispatchArgs{Hostname: "example-dispatch", Region: "us-central1", ClusterOnly: pulumi.BoolRef(true), InboxPrefix: "_INBOX_envoy.dispatch.example-dispatch"}
	_, err := gcp.ResolveDispatch(args)
	require.ErrorContains(t, err, "inboxPrefix")
	seed, _ := testnats.User(t)
	args = dispatchArgs()
	args.InboxPrefix = "_INBOX_envoy.dispatch." + seed
	_, err = gcp.ResolveDispatch(args)
	require.ErrorContains(t, err, "inboxPrefix")
	require.NotContains(t, err.Error(), seed)
}
