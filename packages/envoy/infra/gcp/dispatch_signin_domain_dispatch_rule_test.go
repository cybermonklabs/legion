package gcp_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
)

func TestDispatchRefusesASignInDomainDispatchWouldRefuse(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name string
		args func() *gcp.DispatchArgs
	}{
		{"beside Google sign-in", dispatchArgs},
		{"beside iapAudience", dispatchIAPArgs},
	} {
		for name, domain := range map[string]string{
			"a label of 64 characters": strings.Repeat("a", 64) + ".example.com",
			"more than 253 characters": strings.Repeat(strings.Repeat("a", 62)+".", 4) + "example",
		} {
			t.Run(mode.name+"/"+name, func(t *testing.T) {
				args := mode.args()
				args.SignInDomain = domain
				_, err := gcp.ResolveDispatch(args)
				require.Error(t, err, "Dispatch refuses DISPATCH_SIGNIN_DOMAIN of %d characters at boot", len(domain))
				var refused *core.InputError
				require.ErrorAs(t, err, &refused)
				require.Equal(t, "signInDomain", refused.Input)
			})
		}
	}
}

func TestDispatchRefusesABlankSignInClientId(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	args.SignInClientId = " "
	_, err := gcp.ResolveDispatch(args)
	require.Error(t, err, "Dispatch refuses a blank DISPATCH_SIGNIN_CLIENT_ID at boot")
	var refused *core.InputError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, "signInClientId", refused.Input)
}
