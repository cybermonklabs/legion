package aws_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

func TestWebhookListenerConstructRendersRoleIdentityFromUpstream(t *testing.T) {
	const (
		role       = "arn:aws:iam::123456789012:role/workloads/example-dispatch"
		other      = "arn:aws:iam::123456789012:role/workloads/example-agent"
		roleSource = "urn:pulumi:s::p::aws:iam/role:Role::example-dispatch"
		listSource = "urn:pulumi:s::p::example:iam:RoleList::example-admitted"
		projected  = "cluster=https://oidc.example/id/cluster,workers=https://workers.example/oidc"
		subject    = "system:serviceaccount:agents:example-daemon=cluster"
	)
	in := listenerInputs(t, fromUpstream)
	in["oidcIssuer"] = property.New(projected)
	in["oidcAudience"] = property.New("envoy-listener")
	in["oidcAccounts"] = property.New(property.NewArray([]property.Value{property.New(subject)}))
	in["awsOidcIssuer"] = property.New("https://issuer.aws.example/account")
	in["awsOidcAudience"] = property.New("amazon-listener")
	in["awsOidcRoles"] = property.New(property.NewArray([]property.Value{property.New(role), property.New(other)})).WithDependencies([]resource.URN{listSource})
	in["dispatchPrincipal"] = property.New(role).WithDependencies([]resource.URN{roleSource})
	m, _, err := construct(t, webhookListenerType, "example-listener", in, false)
	require.NoError(t, err)
	children := listenerRegistrationChildren(t, m)
	task := "example-listener-task"
	containers := containerDefinitions(t, children, task)
	require.Len(t, containers, 1)
	env := make(map[string]string)
	for _, setting := range containers[0]["environment"].([]any) {
		e := setting.(map[string]any)
		env[e["name"].(string)] = e["value"].(string)
	}
	require.Equal(t, projected, env["ENVOY_OIDC_ISSUER"])
	require.Equal(t, "envoy-listener", env["ENVOY_OIDC_AUDIENCE"])
	require.Equal(t, subject, env["ENVOY_OIDC_ACCOUNTS"])
	require.Equal(t, "https://issuer.aws.example/account", env["ENVOY_OIDC_AWS_ISSUER"])
	require.Equal(t, "amazon-listener", env["ENVOY_OIDC_AWS_AUDIENCE"])
	require.Equal(t, role+","+other, env["ENVOY_OIDC_AWS_ROLES"])
	require.Equal(t, role, env["ENVOY_DISPATCH_PRINCIPAL"])
	require.Contains(t, containers[0]["secrets"], map[string]any{"name": "ENVOY_API_TOKEN", "valueFrom": in["apiTokenSecretArn"].AsString()})
	require.Subset(t, children[task].RPC.GetPropertyDependencies()["containerDefinitions"].GetUrns(), []string{roleSource, listSource})
}
