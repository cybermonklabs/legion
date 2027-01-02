package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

const (
	exampleListenerIDTokenAccount  = "dispatch-cipher@example-project.iam.gserviceaccount.com"
	exampleListenerIDTokenAudience = "https://dispatch-listener.example"
)

func setListenerIDToken(a *gcp.DispatchArgs) {
	a.ListenerIdTokenAccount, a.ListenerIdTokenAudience = exampleListenerIDTokenAccount, exampleListenerIDTokenAudience
}

func TestDispatchPresentsTheMintedGoogleIdentityWhenItsInputsAreGiven(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	setListenerIDToken(args)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	app, listener := appEnv(t, m), listenerEnv(t, m)

	require.Equal(t, exampleListenerIDTokenAccount, app["ENVOY_ACCOUNT_ID_TOKEN_ACCOUNT"])
	require.Equal(t, exampleListenerIDTokenAudience, app["ENVOY_ACCOUNT_ID_TOKEN_AUDIENCE"])
	require.NotContains(t, app, "ENVOY_ACCOUNT_TOKEN_FILE", "the minted token replaces the projected one")
	pod := deploymentPodTemplate(t, m, "example-dispatch")
	for _, item := range pod["spec"].(map[string]any)["volumes"].([]any) {
		require.NotEqual(t, "envoy-listener-account-token", item.(map[string]any)["name"], "the app mounts no projected token for the listener")
	}

	require.Equal(t, exampleListenerIDTokenAudience, listener["ENVOY_OIDC_GOOGLE_AUDIENCE"])
	require.Equal(t, exampleListenerIDTokenAccount, listener["ENVOY_OIDC_GOOGLE_ACCOUNTS"])
	require.Equal(t, exampleListenerIDTokenAccount, listener["ENVOY_DISPATCH_PRINCIPAL"])
	for _, name := range []string{"ENVOY_OIDC_ISSUER", "ENVOY_OIDC_AUDIENCE", "ENVOY_OIDC_ACCOUNTS"} {
		require.NotContains(t, listener, name, "the listener verifies Dispatch on the Google pair alone")
	}
}

func TestDispatchRefusesAHalfGivenOrMalformedMintedIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, refusal string
		edit                 func(*gcp.DispatchArgs)
	}{
		{"an account with no audience", "listenerIdTokenAudience", "listenerIdTokenAudience is required when listenerIdTokenAccount is set",
			func(a *gcp.DispatchArgs) { a.ListenerIdTokenAccount = exampleListenerIDTokenAccount }},
		{"an audience with no account", "listenerIdTokenAccount", "listenerIdTokenAccount is required when listenerIdTokenAudience is set",
			func(a *gcp.DispatchArgs) { a.ListenerIdTokenAudience = exampleListenerIDTokenAudience }},
		{"an account that is no service account address", "listenerIdTokenAccount", "listenerIdTokenAccount must be <account>@<project>.iam.gserviceaccount.com",
			func(a *gcp.DispatchArgs) {
				setListenerIDToken(a)
				a.ListenerIdTokenAccount = "dispatch-cipher@example.com"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := dispatchArgs()
			tc.edit(args)
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, tc.input)
			require.ErrorContains(t, err, tc.refusal)
		})
	}
}
