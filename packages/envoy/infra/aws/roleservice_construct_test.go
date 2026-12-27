package aws_test

import (
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func TestRoleServiceConstructPreservesExplicitModeAndUpstreamAuthorityInputs(t *testing.T) {
	const roleType = "envoy-infra:aws:RoleService"
	for _, row := range []struct {
		name string
		mode *string
		want string
	}{
		{"omitted defaults public", nil, "projectAccessUrl"},
		{"explicit empty refuses", new(""), "projectAccessMode"},
		{"explicit named-only", new("named-only"), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := exampleRoleServiceArgs()
			args.ProjectAccessMode = row.mode
			m := newMocks()
			_, err := pulumitest.Construct(t, m, roleType, "example-roles", inputs(t, args, fromUpstream), false,
				map[tokens.Package]p.ProviderReference{
					"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
					"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
				})
			if row.want != "" {
				require.ErrorContains(t, err, row.want)
				return
			}
			require.NoError(t, err)
			runtime := renderedTaskOf(t, childrenOf(t, m), "example-roles-task")
			require.NotContains(t, runtime.containers, "dispatch-token-writer")
			require.Equal(t, map[string]string{"ENVOY_ROLE_PROJECT_ACCESS_MODE": "named-only"}, projectAccessEnvironment(runtime.env("role-service")))
		})
	}
	t.Run("resolved public fields keep upstream dependency", func(t *testing.T) {
		args := publicRoleServiceArgs()
		m := newMocks()
		values := inputs(t, args, fromUpstream)
		values["projectAccessAudience"] = property.New("envoy-dispatch")
		_, err := pulumitest.Construct(t, m, roleType, "example-roles", values, false,
			map[tokens.Package]p.ProviderReference{
				"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
				"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
			})
		require.NoError(t, err)
		children := childrenOf(t, m)
		require.Contains(t, children["example-roles-task"].RPC.GetPropertyDependencies()["containerDefinitions"].GetUrns(), string(upstream))
		require.Contains(t, children["example-roles-project-access-ingress-task"].RPC.GetPropertyDependencies()["securityGroupId"].GetUrns(), string(upstream))
		require.Contains(t, children["example-roles-provision"].RPC.GetPropertyDependencies()["triggers"].GetUrns(), string(upstream))
		runtime := renderedTaskOf(t, children, "example-roles-task")
		require.Equal(t, map[string]string{
			"ENVOY_ROLE_PROJECT_ACCESS_URL":        "https://dispatch.internal.example",
			"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy-dispatch-token/token",
		}, projectAccessEnvironment(runtime.env("role-service")))
	})
}
