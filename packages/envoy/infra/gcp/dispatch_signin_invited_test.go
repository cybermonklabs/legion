package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
)

func withSignInInvited(base func() *gcp.DispatchArgs) func() *gcp.DispatchArgs {
	return func() *gcp.DispatchArgs {
		args := base()
		args.SignInInvited = true
		return args
	}
}

// signInInvited renders DISPATCH_SIGNIN_INVITED=on beside Google sign-in with a domain, right after
// the Workspace's domains, and renders no DISPATCH_SIGNIN_INVITED where it is false.
func TestDispatchSignInInvitedRendersWithSignIn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, after string
		args        func() *gcp.DispatchArgs
	}{
		{"beside the front door", "DISPATCH_SIGNIN_DOMAIN", withSignInInvited(dispatchArgs)},
		{"beside publicOrigin", "DISPATCH_SIGNIN_DOMAIN", withSignInInvited(dispatchPublicOriginArgs)},
		{"beside the Workspace's domains", "DISPATCH_SIGNIN_WORKSPACE_DOMAINS",
			withSignInInvited(withWorkspaceDomains(dispatchArgs, dispatchWorkspaceDomains...))},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, err := runDispatch(t, row.args(), true)
			require.NoError(t, err)
			require.Equal(t, "on", appEnv(t, m)["DISPATCH_SIGNIN_INVITED"])
			requireRightAfter(t, m, row.after, "DISPATCH_SIGNIN_INVITED")
		})
	}
	for _, row := range []struct {
		name string
		args func() *gcp.DispatchArgs
	}{
		{"false beside the front door", dispatchArgs},
		{"false beside publicOrigin", dispatchPublicOriginArgs},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, err := runDispatch(t, row.args(), true)
			require.NoError(t, err)
			require.NotContains(t, appEnv(t, m), "DISPATCH_SIGNIN_INVITED")
		})
	}
}

// signInInvited is refused, naming it, wherever Dispatch runs no Google sign-in with a domain:
// without the sign-in inputs, in a sandbox and beside iapAudience. Nothing of Dispatch's registers.
func TestDispatchRefusesASignInInvitedItCannotServe(t *testing.T) {
	t.Parallel()
	const (
		needsSignIn = "signInInvited needs Google sign-in with a domain: it lets that sign-in admit an invited person outside the Workspace that " +
			"signInDomain names, and Dispatch refuses DISPATCH_SIGNIN_INVITED beside any other sign-in; set the sign-in inputs, or unset signInInvited " +
			"(the sign-in inputs are set together or not at all; unset: signInClientId, signInClientSecret, signInDomain)"
		inSandbox = "signInInvited configures browser sign-in, which needs an https origin, the tailnet inputs' or publicOrigin: without either " +
			"Dispatch is reached at an in-cluster http:// address, which no OAuth provider takes as a redirect origin, so no browser could sign in; " +
			"unset signInInvited, or set the tailnet inputs or publicOrigin"
		besideIAP = "signInInvited configures Google sign-in, which iapAudience replaces: IAP signs a person in and Dispatch names them from " +
			"IAP's signed header, so it runs no sign-in of its own; unset signInInvited, or unset iapAudience"
	)
	publicOriginWithoutSignIn := func() *gcp.DispatchArgs {
		args := dispatchPublicOriginArgs()
		args.SignInClientId, args.SignInClientSecret, args.SignInDomain = "", nil, ""
		return args
	}
	for _, row := range []struct {
		name, want string
		args       func() *gcp.DispatchArgs
	}{
		{"beside the front door with no Google sign-in", needsSignIn, withSignInInvited(dispatchTailnetWithoutSignInArgs)},
		{"beside publicOrigin with no Google sign-in", needsSignIn, withSignInInvited(publicOriginWithoutSignIn)},
		{"in a sandbox", inSandbox, withSignInInvited(dispatchSandboxArgs)},
		{"beside iapAudience", besideIAP, withSignInInvited(dispatchIAPArgs)},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := gcp.ResolveDispatch(row.args())
			require.EqualError(t, err, row.want)
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, "signInInvited", refused.Input)
			m, err := runDispatch(t, row.args(), true)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			require.NotContains(t, m.Types(), "kubernetes:apps/v1:Deployment", "nothing of Dispatch's registers")
		})
	}
}

func TestConstructRendersSignInInvitedInAPreview(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["signInInvited"] = property.New(true)
	m, _, err := constructDispatch(t, inputs, true)
	require.NoError(t, err)
	require.Equal(t, "on", appEnv(t, m)["DISPATCH_SIGNIN_INVITED"])
	requireRightAfter(t, m, "DISPATCH_SIGNIN_DOMAIN", "DISPATCH_SIGNIN_INVITED")
}
