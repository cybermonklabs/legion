package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDispatchGetsTheSecondSetOfNATSServersOnlyWithItsInput(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			unset, err := runDispatch(t, mode.args(), true)
			require.NoError(t, err)
			require.NotContains(t, appEnv(t, unset), "DISPATCH_NATIVE_NATS_URLS")

			args := mode.args()
			args.NativeNatsUrls = []string{"nats://one.example:4222", "nats://two.example:4222"}
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, "nats://one.example:4222,nats://two.example:4222", appEnv(t, m)["DISPATCH_NATIVE_NATS_URLS"])
			requireOnlyTheAppEnvDiffers(t, unset, m, "DISPATCH_NATIVE_NATS_URLS")
		})
	}
}

func TestDispatchRefusesASecondSetThatItCouldNotDial(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		urls    []string
		refusal string
	}{
		{[]string{"nats://one.example:4222", " "}, "nativeNatsUrls[1] is empty"},
		{[]string{"nats://one.example:4222,nats://two.example:4222"}, "nativeNatsUrls[0] contains a comma"},
		{[]string{"nats://127.0.0.1:4222"}, "nativeNatsUrls[0] names a local NATS server"},
		{[]string{"nats://one.example:4222", "ws://two.example:80"}, "nativeNatsUrls[1] cannot be read"},
	} {
		args := dispatchArgs()
		args.NativeNatsUrls = row.urls
		_, err := runDispatch(t, args, true)
		requireInputError(t, err, "nativeNatsUrls")
		require.ErrorContains(t, err, row.refusal)
	}
}
