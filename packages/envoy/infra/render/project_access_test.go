package render_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func publicRuntimeFlags(rest ...string) []string {
	base := roleRuntimeFlags()
	base = base[:len(base)-2]
	return append(base, rest...)
}

func projectAccessEnvironment(env map[string]string) map[string]string {
	settings := map[string]string{}
	for name, value := range env {
		if strings.HasPrefix(name, "ENVOY_ROLE_PROJECT_ACCESS_") {
			settings[name] = value
		}
	}
	return settings
}

func TestRoleServicePublicAuthorityRenderFlags(t *testing.T) {
	base := publicRuntimeFlags("--project-access-url", "https://dispatch.example", "--project-access-audience", "envoy-dispatch")
	https := renderedContainers(t, append(append([]string{}, base...), "--project-access-security-group-id", "sg-dispatch")...)
	require.Len(t, https, 3)
	require.Equal(t, map[string]string{
		"ENVOY_ROLE_PROJECT_ACCESS_URL":        "https://dispatch.example",
		"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy-dispatch-token/token",
	}, projectAccessEnvironment(envOf(https["role-service"])))
	explicit := renderedContainers(t, append(append([]string{}, base...), "--project-access-security-group-id", "sg-dispatch", "--project-access-mode", "public")...)
	require.Equal(t, https, explicit)
	require.Equal(t, []any{"sts", "--audience", "envoy-dispatch", "--token-file", "/run/envoy-dispatch-token/token"}, https["dispatch-token-writer"]["command"])
	tailnet := renderedContainers(t, append(append([]string{}, base...),
		"--project-access-tailnet-image", exampleImage, "--project-access-tailnet-client-secret-arn", placeholderArn+"role-client",
		"--project-access-tailnet-hostname", "role-client", "--project-access-tailnet-tag", "tag:role-client")...)
	require.Len(t, tailnet, 4)
	require.Equal(t, map[string]string{
		"ENVOY_ROLE_PROJECT_ACCESS_URL":        "https://dispatch.example",
		"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy-dispatch-token/token",
		"ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL":  "socks5h://127.0.0.1:1055",
	}, projectAccessEnvironment(envOf(tailnet["role-service"])))
	require.NotContains(t, envOf(tailnet["role-service"]), "HTTPS_PROXY")
	require.NotContains(t, envOf(tailnet["project-access-tailnet"]), "TS_SERVE_CONFIG")
	require.NotContains(t, tailnet["project-access-tailnet"], "portMappings")
}

func TestRoleServicePublicAuthorityRenderRefusals(t *testing.T) {
	for _, row := range []struct {
		name, flag string
		args       []string
	}{
		{"default is public", "--project-access-url", nil},
		{"explicit empty mode", "--project-access-mode", []string{"--project-access-mode", ""}},
		{"unknown mode", "--project-access-mode", []string{"--project-access-mode", "private"}},
		{"missing audience", "--project-access-audience", []string{"--project-access-url", "https://dispatch.example"}},
		{"missing transport", "--project-access-security-group-id", []string{"--project-access-url", "https://dispatch.example", "--project-access-audience", "envoy-dispatch"}},
		{"two transports", "--project-access-tailnet-image", []string{"--project-access-url", "https://dispatch.example", "--project-access-audience", "envoy-dispatch", "--project-access-security-group-id", "sg-dispatch", "--project-access-tailnet-hostname", "role-client"}},
		{"partial tailnet", "--project-access-tailnet-image", []string{"--project-access-url", "https://dispatch.example", "--project-access-audience", "envoy-dispatch", "--project-access-tailnet-hostname", "role-client"}},
		{"HTTP refused", "--project-access-url", []string{"--project-access-url", "http://dispatch.example", "--project-access-audience", "envoy-dispatch", "--project-access-security-group-id", "sg-dispatch"}},
		{"multiple audiences", "--project-access-audience", []string{"--project-access-url", "https://dispatch.example", "--project-access-audience", "envoy-dispatch,envoy-nats", "--project-access-security-group-id", "sg-dispatch"}},
		{"named URL supplied empty", "--project-access-url", []string{"--project-access-mode", "named-only", "--project-access-url", ""}},
		{"named audience supplied empty", "--project-access-audience", []string{"--project-access-mode", "named-only", "--project-access-audience", ""}},
		{"named transport supplied", "--project-access-security-group-id", []string{"--project-access-mode", "named-only", "--project-access-security-group-id", ""}},
	} {
		t.Run(row.name, func(t *testing.T) {
			stdout, stderr, code := run(publicRuntimeFlags(row.args...)...)
			require.Equal(t, 2, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, row.flag)
		})
	}
}

func TestDispatchServiceIdentityRenderFlags(t *testing.T) {
	containers := renderedContainers(t, dispatchFlags("--oidc-issuer", "aws=https://issuer.example", "--oidc-audience", "envoy-dispatch",
		"--oidc-sts-issuer", "aws", "--project-visibility-reader", "arn:aws:iam::000000000000:role/envoy/role-service=aws")...)
	env := envOf(containers["dispatch"])
	require.Equal(t, "aws=https://issuer.example", env["DISPATCH_OIDC_ISSUER"])
	require.Equal(t, "envoy-dispatch", env["DISPATCH_OIDC_AUDIENCE"])
	require.Equal(t, "aws", env["DISPATCH_OIDC_STS_ISSUERS"])
	require.Equal(t, "arn:aws:iam::000000000000:role/envoy/role-service=aws", env["DISPATCH_PROJECT_VISIBILITY_READERS"])
	require.NotContains(t, env, "DISPATCH_SIGNIN_ISSUER")
	require.NotContains(t, env, "DISPATCH_ACCESS_ACCOUNTS")
	for _, row := range []struct {
		name, flag string
		args       []string
	}{
		{"unnamed issuer", "--oidc-issuer", []string{"--oidc-issuer", "https://issuer.example", "--oidc-audience", "envoy-dispatch"}},
		{"STS unknown alias", "--oidc-sts-issuer", []string{"--oidc-issuer", "aws=https://issuer.example", "--oidc-audience", "envoy-dispatch", "--oidc-sts-issuer", "other"}},
		{"STS duplicate alias", "--oidc-sts-issuer", []string{"--oidc-issuer", "aws=https://issuer.example", "--oidc-audience", "envoy-dispatch", "--oidc-sts-issuer", "aws", "--oidc-sts-issuer", "aws"}},
		{"reader wrong audience", "--oidc-audience", []string{"--oidc-issuer", "aws=https://issuer.example", "--oidc-audience", "envoy-nats", "--project-visibility-reader", "reader=aws"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			stdout, stderr, code := run(dispatchFlags(row.args...)...)
			require.Equal(t, 2, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, row.flag)
		})
	}
}
