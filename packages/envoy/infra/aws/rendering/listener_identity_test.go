package rendering_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
)

func TestListenerChecksIdentityConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, options, repair, nameInTask, valueInTask string
	}{
		{"bare issuer without an allowlist", `{"OidcIssuer":"https://issuer.example/cluster","OidcAudience":"envoy"}`,
			"", "ENVOY_OIDC_ISSUER", "https://issuer.example/cluster"},
		{"bare issuer with its Dispatch subject", `{"OidcIssuer":"https://issuer.example/cluster","OidcAudience":"envoy","DispatchPrincipal":"system:serviceaccount:dispatch:example"}`,
			"", "ENVOY_DISPATCH_PRINCIPAL", "system:serviceaccount:dispatch:example"},
		{"named issuer with its Dispatch subject", `{"OidcIssuer":"cluster=https://issuer.example/cluster","OidcAudience":"envoy","OidcAccounts":["dispatcher=cluster"],"DispatchPrincipal":"dispatcher=cluster"}`,
			"", "ENVOY_DISPATCH_PRINCIPAL", "dispatcher=cluster"},
		{"audience without issuer", `{"OidcAudience":"envoy"}`,
			`{"OidcIssuer":"https://issuer.example/cluster"}`, "ENVOY_OIDC_AUDIENCE", "envoy"},
		{"issuer without audience", `{"OidcIssuer":"https://issuer.example/cluster"}`,
			`{"OidcAudience":"envoy"}`, "ENVOY_OIDC_AUDIENCE", "envoy"},
		{"accounts without verifier", `{"OidcAccounts":["system:serviceaccount:agents:example"]}`,
			`{"OidcIssuer":"https://issuer.example/cluster","OidcAudience":"envoy"}`, "ENVOY_OIDC_ACCOUNTS", "system:serviceaccount:agents:example"},
		{"unknown issuer name", `{"OidcIssuer":"cluster=https://issuer.example/cluster","OidcAudience":"envoy","OidcAccounts":["daemon=other"]}`,
			`{"OidcAccounts":["daemon=cluster"]}`, "ENVOY_OIDC_ACCOUNTS", "daemon=cluster"},
		{"blank account", `{"OidcIssuer":"https://issuer.example/cluster","OidcAudience":"envoy","OidcAccounts":[" "]}`,
			`{"OidcAccounts":["system:serviceaccount:agents:example"]}`, "ENVOY_OIDC_ACCOUNTS", "system:serviceaccount:agents:example"},
		{"malformed projected issuer", `{"OidcIssuer":"cluster=issuer.example","OidcAudience":"envoy"}`,
			`{"OidcIssuer":"cluster=https://issuer.example"}`, "ENVOY_OIDC_ISSUER", "cluster=https://issuer.example"},
		{"AWS issuer without roles", `{"AwsOidcIssuer":"https://issuer.aws.example","AwsOidcAudience":"envoy"}`,
			`{"AwsOidcRoles":["arn:aws:iam::123456789012:role/example"]}`, "ENVOY_OIDC_AWS_ROLES", "arn:aws:iam::123456789012:role/example"},
		{"AWS issuer with wildcard role", `{"AwsOidcIssuer":"https://issuer.aws.example","AwsOidcAudience":"envoy","AwsOidcRoles":["arn:aws:iam::123456789012:role/example-*"]}`,
			`{"AwsOidcRoles":["arn:aws:iam::123456789012:role/example-one"]}`, "ENVOY_OIDC_AWS_ROLES", "arn:aws:iam::123456789012:role/example-one"},
		{"same issuer in two verifiers", `{"OidcIssuer":"cluster=https://issuer.example","OidcAudience":"envoy","AwsOidcIssuer":"https://issuer.example","AwsOidcAudience":"envoy","AwsOidcRoles":["arn:aws:iam::123456789012:role/example"]}`,
			`{"AwsOidcIssuer":"https://issuer.aws.example"}`, "ENVOY_OIDC_AWS_ISSUER", "https://issuer.aws.example"},
		{"unlisted Dispatch role", `{"AwsOidcIssuer":"https://issuer.aws.example","AwsOidcAudience":"envoy","AwsOidcRoles":["arn:aws:iam::123456789012:role/example-dispatch"],"DispatchPrincipal":"arn:aws:iam::123456789012:role/example-other"}`,
			`{"AwsOidcRoles":["arn:aws:iam::123456789012:role/example-dispatch","arn:aws:iam::123456789012:role/example-other"]}`, "ENVOY_DISPATCH_PRINCIPAL", "arn:aws:iam::123456789012:role/example-other"},
		{"unlisted named Dispatch subject", `{"OidcIssuer":"cluster=https://issuer.example/cluster","OidcAudience":"envoy","OidcAccounts":["dispatcher=cluster"],"DispatchPrincipal":"other=cluster"}`,
			`{"OidcAccounts":["dispatcher=cluster","other=cluster"]}`, "ENVOY_DISPATCH_PRINCIPAL", "other=cluster"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := listenerEnv()
			env.NatsUrls = []string{"nats://hub.example:4222"}
			env.Webhooks = nil
			withoutGitHub(&env)
			require.NoError(t, json.Unmarshal([]byte(tc.options), &env))
			render := func() (string, error) {
				return rendering.ListenerContainerDefinitions(rendering.ListenerContainer{Env: env, ApiTokenSecretArn: "arn:example"})
			}
			if tc.repair != "" {
				var input *core.InputError
				require.ErrorAs(t, env.Check(), &input)
				task, err := render()
				require.ErrorAs(t, err, &input)
				require.Empty(t, task)
				require.NoError(t, json.Unmarshal([]byte(tc.repair), &env))
			}
			require.NoError(t, env.Check())
			task, err := render()
			require.NoError(t, err)
			var containers []struct {
				Environment []struct {
					Name  string
					Value string
				}
			}
			require.NoError(t, json.Unmarshal([]byte(task), &containers))
			require.Len(t, containers, 1)
			environment := make(map[string]string)
			for _, entry := range containers[0].Environment {
				environment[entry.Name] = entry.Value
			}
			require.Equal(t, tc.valueInTask, environment[tc.nameInTask])
		})
	}
}

func TestListenerRendersRoleARNsWithLiteralCommas(t *testing.T) {
	const role = "arn:aws:iam::123456789012:role/work=loads,example/dispatch=blue,green"
	const other = "arn:aws:iam::123456789012:role/other"
	env := listenerEnv()
	env.NatsUrls = []string{"nats://hub.example:4222"}
	env.AwsOidcIssuer = "https://issuer.aws.example"
	env.AwsOidcAudience = "envoy"
	env.AwsOidcRoles = []string{role, other}
	env.DispatchPrincipal = role
	require.NoError(t, env.Check())
	variables, err := env.Variables()
	require.NoError(t, err)
	var roles []string
	for _, variable := range variables {
		if value, ok := strings.CutPrefix(variable, "ENVOY_OIDC_AWS_ROLES="); ok {
			require.NoError(t, json.Unmarshal([]byte(value), &roles))
		}
	}
	require.Equal(t, []string{role, other}, roles)
	require.Contains(t, variables, "ENVOY_DISPATCH_PRINCIPAL="+role)
}
