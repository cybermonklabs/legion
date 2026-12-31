package aws_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDispatchPublishesSeparateAWSIdentityFilesForTheListenerAndBroker(t *testing.T) {
	t.Parallel()
	args := minimalDispatchArgs()
	require.NoError(t, json.Unmarshal([]byte(`{
		"envoyAwsTokenAudience": "dispatch-listener.example",
		"broker": {"url": "https://broker.example.com", "audience": "dispatch-broker.example", "awsRoleToken": true}
	}`), args))
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	env, _ := dispatchContainerOf(t, children)
	require.Equal(t, "/run/dispatch-listener/token", env["ENVOY_ACCOUNT_TOKEN_FILE"])
	require.Equal(t, "/run/dispatch-broker-caller/token", env["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"])
	for _, row := range []struct{ container, audience, path string }{
		{"dispatch-listener-token", "dispatch-listener.example", "/run/dispatch-listener/token"},
		{"broker-caller", "dispatch-broker.example", "/run/dispatch-broker-caller/token"},
	} {
		writer := renderedContainerOf(t, children, "dispatch-task", row.container)
		require.Equal(t, []string{"envoy-infra", "aws-role-token"}, writer.EntryPoint)
		require.Equal(t, []string{"--audience", row.audience, "--file", row.path, "--owner", "envoy"}, writer.Command)
	}
	policy := inputsOf(t, children, "dispatch-task-mint-role-token")["policy"].(string)
	var document struct {
		Statement []struct {
			Action    string
			Condition map[string]map[string]any
		}
	}
	require.NoError(t, json.Unmarshal([]byte(policy), &document))
	require.Len(t, document.Statement, 1)
	require.Equal(t, "sts:GetWebIdentityToken", document.Statement[0].Action)
	require.ElementsMatch(t, []any{"dispatch-listener.example", "dispatch-broker.example"},
		document.Statement[0].Condition["ForAllValues:StringEquals"]["sts:IdentityTokenAudience"])
}

func TestDispatchRejectsAWSTokensWhenTheLegacyEKSCredentialsAreAlsoConfigured(t *testing.T) {
	t.Parallel()
	args := minimalDispatchArgs()
	require.NoError(t, json.Unmarshal([]byte(`{
		"broker": {"url": "https://broker.example.com", "audience": "dispatch-broker.example", "awsRoleToken": true, "namespace": "apps"}
	}`), args))
	_, err := runDefaultDispatch(t, args)
	require.ErrorContains(t, err, "broker.awsRoleToken")
}
