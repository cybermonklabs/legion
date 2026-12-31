package rendering_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

func TestListenerChecksIdentityConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, options, refused string
	}{
		{"bare issuer without an allowlist", `{"OidcIssuer":"https://issuer.example/cluster","OidcAudience":"envoy"}`, ""},
		{"bare issuer with its Dispatch subject", `{"OidcIssuer":"https://issuer.example/cluster","OidcAudience":"envoy","DispatchPrincipal":"system:serviceaccount:dispatch:example"}`, ""},
		{"named issuer with its Dispatch subject", `{"OidcIssuer":"cluster=https://issuer.example/cluster","OidcAudience":"envoy","OidcAccounts":["dispatcher=cluster"],"DispatchPrincipal":"dispatcher=cluster"}`, ""},
		{"audience without issuer", `{"OidcAudience":"envoy"}`, "oidcIssuer"},
		{"issuer without audience", `{"OidcIssuer":"https://issuer.example/cluster"}`, "oidcAudience"},
		{"accounts without verifier", `{"OidcAccounts":["system:serviceaccount:agents:example"]}`, "oidcIssuer"},
		{"unknown issuer name", `{"OidcIssuer":"cluster=https://issuer.example/cluster","OidcAudience":"envoy","OidcAccounts":["daemon=other"]}`, "oidcAccounts[0]"},
		{"blank account", `{"OidcIssuer":"https://issuer.example/cluster","OidcAudience":"envoy","OidcAccounts":[" "]}`, "oidcAccounts[0]"},
		{"malformed projected issuer", `{"OidcIssuer":"cluster=issuer.example","OidcAudience":"envoy"}`, "oidcIssuer"},
		{"AWS issuer without roles", `{"AwsOidcIssuer":"https://issuer.aws.example","AwsOidcAudience":"envoy"}`, "awsOidcRoles"},
		{"AWS issuer with wildcard role", `{"AwsOidcIssuer":"https://issuer.aws.example","AwsOidcAudience":"envoy","AwsOidcRoles":["arn:aws:iam::123456789012:role/example-*"]}`, "awsOidcRoles[0]"},
		{"same issuer in two verifiers", `{"OidcIssuer":"cluster=https://issuer.example","OidcAudience":"envoy","AwsOidcIssuer":"https://issuer.example","AwsOidcAudience":"envoy","AwsOidcRoles":["arn:aws:iam::123456789012:role/example"]}`, "awsOidcIssuer"},
		{"unlisted Dispatch role", `{"AwsOidcIssuer":"https://issuer.aws.example","AwsOidcAudience":"envoy","AwsOidcRoles":["arn:aws:iam::123456789012:role/example-dispatch"],"DispatchPrincipal":"arn:aws:iam::123456789012:role/example-other"}`, "dispatchPrincipal"},
		{"unlisted named Dispatch subject", `{"OidcIssuer":"cluster=https://issuer.example/cluster","OidcAudience":"envoy","OidcAccounts":["dispatcher=cluster"],"DispatchPrincipal":"other=cluster"}`, "dispatchPrincipal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := listenerEnv()
			require.NoError(t, json.Unmarshal([]byte(tc.options), &env))
			err := env.Check()
			if tc.refused == "" {
				require.NoError(t, err)
				return
			}
			var input *core.InputError
			require.ErrorAs(t, err, &input)
			require.Equal(t, tc.refused, input.Input)
		})
	}
}
