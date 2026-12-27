package rendering_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

func TestDispatchServiceIdentityIsSeparateFromBrowserSignIn(t *testing.T) {
	service := rendering.DispatchServiceIdentity{
		Issuer:   "aws=https://example-account.tokens.sts.global.api.aws,machine=https://issuer.example",
		Audience: "envoy-dispatch", STSIssuers: []string{"aws"},
		ProjectVisibilityReaders: []string{"arn:aws:iam::000000000000:role/envoy/role-service=aws", "system:serviceaccount:envoy:role-service=machine"},
	}
	require.NoError(t, service.Check())
	raw := rendering.DispatchContainerDefinitions(rendering.DispatchContainers{
		Name: "dispatch", Image: "example-image", ServiceIdentity: service,
		SignIn: &rendering.DispatchSignIn{Issuer: "https://browser.example", ClientID: "browser", Group: "users", ClientSecretArn: "browser-secret"},
	})
	var containers []map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &containers))
	env := containerEnvironment(containers[0])
	require.Equal(t, service.Issuer, env["DISPATCH_OIDC_ISSUER"])
	require.Equal(t, "envoy-dispatch", env["DISPATCH_OIDC_AUDIENCE"])
	require.Equal(t, "aws", env["DISPATCH_OIDC_STS_ISSUERS"])
	require.Equal(t, "arn:aws:iam::000000000000:role/envoy/role-service=aws,system:serviceaccount:envoy:role-service=machine", env["DISPATCH_PROJECT_VISIBILITY_READERS"])
	require.Equal(t, "https://browser.example", env["DISPATCH_SIGNIN_ISSUER"])
	for _, name := range []string{"DISPATCH_ACCESS_ACCOUNTS", "DISPATCH_PRIVACY_STORES", "DISPATCH_PRIVACY_ADMINS", "DISPATCH_PROJECT_REPOSITORY_READERS", "DISPATCH_OIDC_ACCOUNTS"} {
		require.NotContains(t, env, name)
	}
}

func TestDispatchServiceIdentityRefusesUnknownAndImplicitIssuerModes(t *testing.T) {
	for _, row := range []struct {
		name, input string
		value       rendering.DispatchServiceIdentity
	}{
		{"audience alone", "oidcIssuer", rendering.DispatchServiceIdentity{Audience: "envoy-dispatch"}},
		{"issuer alone", "oidcAudience", rendering.DispatchServiceIdentity{Issuer: "aws=https://issuer.example"}},
		{"unnamed issuer", "oidcIssuer", rendering.DispatchServiceIdentity{Issuer: "https://issuer.example", Audience: "envoy-dispatch"}},
		{"HTTP issuer", "oidcIssuer", rendering.DispatchServiceIdentity{Issuer: "aws=http://issuer.example", Audience: "envoy-dispatch"}},
		{"duplicate aliases", "oidcIssuer", rendering.DispatchServiceIdentity{Issuer: "aws=https://issuer.example,aws=https://second.example", Audience: "envoy-dispatch"}},
		{"unknown STS alias", "oidcStsIssuers", rendering.DispatchServiceIdentity{Issuer: "aws=https://issuer.example", Audience: "envoy-dispatch", STSIssuers: []string{"other"}}},
		{"empty STS alias", "oidcStsIssuers", rendering.DispatchServiceIdentity{Issuer: "aws=https://issuer.example", Audience: "envoy-dispatch", STSIssuers: []string{""}}},
		{"duplicate STS alias", "oidcStsIssuers", rendering.DispatchServiceIdentity{Issuer: "aws=https://issuer.example", Audience: "envoy-dispatch", STSIssuers: []string{"aws", "aws"}}},
		{"reader without issuer", "projectVisibilityReaders", rendering.DispatchServiceIdentity{Issuer: "aws=https://issuer.example", Audience: "envoy-dispatch", ProjectVisibilityReaders: []string{"reader"}}},
		{"reader unknown issuer", "projectVisibilityReaders", rendering.DispatchServiceIdentity{Issuer: "aws=https://issuer.example", Audience: "envoy-dispatch", ProjectVisibilityReaders: []string{"reader=other"}}},
		{"STS reader is not role", "projectVisibilityReaders", rendering.DispatchServiceIdentity{Issuer: "aws=https://issuer.example", Audience: "envoy-dispatch", STSIssuers: []string{"aws"}, ProjectVisibilityReaders: []string{"reader=aws"}}},
		{"reader wrong audience", "oidcAudience", rendering.DispatchServiceIdentity{Issuer: "aws=https://issuer.example", Audience: "envoy-nats", ProjectVisibilityReaders: []string{"reader=aws"}}},
	} {
		t.Run(row.name, func(t *testing.T) { require.ErrorContains(t, row.value.Check(), row.input) })
	}
	require.NoError(t, (rendering.DispatchServiceIdentity{}).Check())
}
