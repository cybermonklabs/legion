package aws_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
)

func TestDispatchServiceIdentityRendersNarrowReadersWithoutBrowserChanges(t *testing.T) {
	for _, args := range []*envoyaws.DispatchArgs{minimalDispatchArgs(), listenerDispatchArgs()} {
		args.OidcIssuer, args.OidcAudience = "aws=https://issuer.example", "envoy-dispatch"
		args.OidcStsIssuers = []string{"aws"}
		args.ProjectVisibilityReaders = pulumi.StringArray{pulumi.String(roleRuntimeArn + "=aws").ToStringOutput()}
		children, err := runDefaultDispatch(t, args)
		require.NoError(t, err)
		env := renderedTaskOf(t, children, "dispatch-task").env("dispatch")
		require.Equal(t, "aws=https://issuer.example", env["DISPATCH_OIDC_ISSUER"])
		require.Equal(t, "envoy-dispatch", env["DISPATCH_OIDC_AUDIENCE"])
		require.Equal(t, "aws", env["DISPATCH_OIDC_STS_ISSUERS"])
		require.Equal(t, roleRuntimeArn+"=aws", env["DISPATCH_PROJECT_VISIBILITY_READERS"])
		for _, name := range []string{"DISPATCH_ACCESS_ACCOUNTS", "DISPATCH_PRIVACY_STORES", "DISPATCH_OIDC_ACCOUNTS"} {
			require.NotContains(t, env, name)
		}
		if args.Listener != nil {
			require.Equal(t, "https://cognito-idp.us-west-2.amazonaws.com/us-west-2_example", env["DISPATCH_SIGNIN_ISSUER"])
			require.Equal(t, "dispatch.internal.example", inputsOf(t, children, "dispatch-listener-rule")["conditions"].([]any)[0].(map[string]any)["hostHeader"].(map[string]any)["values"].([]any)[0])
			for _, ruleName := range []string{"dispatch-task-ingress-shared-alb", "dispatch-shared-alb-egress-task"} {
				rule := inputsOf(t, children, ruleName)
				require.Equal(t, 8766.0, rule["fromPort"])
				require.Equal(t, 8766.0, rule["toPort"])
			}
			require.NotContains(t, renderedTaskOf(t, children, "dispatch-task").containers, "tailscale-sidecar")
		} else {
			require.NotContains(t, env, "DISPATCH_SIGNIN_ISSUER")
			require.Contains(t, renderedTaskOf(t, children, "dispatch-task").containers, "tailscale-sidecar")
		}
	}
}

func TestDispatchServiceIdentityRejectsInvalidConfigurationBeforeResources(t *testing.T) {
	for _, row := range []struct {
		name, input string
		edit        func(*envoyaws.DispatchArgs)
	}{
		{"unnamed issuer", "oidcIssuer", func(a *envoyaws.DispatchArgs) {
			a.OidcIssuer = "https://issuer.example"
			a.OidcAudience = "envoy-dispatch"
		}},
		{"audience omitted", "oidcAudience", func(a *envoyaws.DispatchArgs) { a.OidcIssuer = "aws=https://issuer.example" }},
		{"unknown STS alias", "oidcStsIssuers", func(a *envoyaws.DispatchArgs) {
			a.OidcIssuer = "aws=https://issuer.example"
			a.OidcAudience = "envoy-dispatch"
			a.OidcStsIssuers = []string{"other"}
		}},
		{"duplicate STS alias", "oidcStsIssuers", func(a *envoyaws.DispatchArgs) {
			a.OidcIssuer = "aws=https://issuer.example"
			a.OidcAudience = "envoy-dispatch"
			a.OidcStsIssuers = []string{"aws", "aws"}
		}},
		{"readers without issuer", "projectVisibilityReaders", func(a *envoyaws.DispatchArgs) {
			a.ProjectVisibilityReaders = pulumi.StringArray{pulumi.String(roleRuntimeArn + "=aws")}
		}},
		{"reader wrong audience", "oidcAudience", func(a *envoyaws.DispatchArgs) {
			a.OidcIssuer = "aws=https://issuer.example"
			a.OidcAudience = "existing-client-audience"
			a.ProjectVisibilityReaders = pulumi.StringArray{pulumi.String(roleRuntimeArn + "=aws")}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := minimalDispatchArgs()
			row.edit(args)
			_, err := runDefaultDispatch(t, args)
			requireInputError(t, err, row.input)
		})
	}
}
