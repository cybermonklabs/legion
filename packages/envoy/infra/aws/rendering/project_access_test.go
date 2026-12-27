package rendering_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

func projectAccessRuntime() rendering.RoleService {
	return rendering.RoleService{
		Image:    "example.registry/envoy@sha256:0000000000000000000000000000000000000000000000000000000000000000",
		Audience: "envoy-nats", NatsURLs: []string{"nats://hub:4222"},
		AuthorityAddress: "postgres://role_generation_service@authority/role_generation",
		ProjectAccess:    rendering.ProjectAccess{URL: new("https://dispatch.example"), Audience: new("envoy-dispatch"), SecurityGroupID: new("sg-dispatch")},
		LogGroup:         "/ecs/roles", Region: "us-west-2",
	}
}

func roleContainers(t *testing.T, s rendering.RoleService) map[string]map[string]any {
	t.Helper()
	raw, err := rendering.RoleServiceContainerDefinitions(s)
	require.NoError(t, err)
	var list []map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &list))
	out := map[string]map[string]any{}
	for _, container := range list {
		out[container["name"].(string)] = container
	}
	return out
}

func containerEnvironment(c map[string]any) map[string]string {
	out := map[string]string{}
	for _, item := range c["environment"].([]any) {
		pair := item.(map[string]any)
		out[pair["name"].(string)] = pair["value"].(string)
	}
	return out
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

func TestRoleServicePublicAuthorityUsesSeparateSingleAudienceWriters(t *testing.T) {
	containers := roleContainers(t, projectAccessRuntime())
	require.Len(t, containers, 3)
	runtime := containers["role-service"]
	env := containerEnvironment(runtime)
	require.Equal(t, map[string]string{
		"ENVOY_ROLE_PROJECT_ACCESS_URL":        "https://dispatch.example",
		"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy-dispatch-token/token",
	}, projectAccessEnvironment(env))
	require.NotContains(t, env, "HTTPS_PROXY")
	require.Equal(t, []any{
		map[string]any{"containerName": "nats-token-writer", "condition": "HEALTHY"},
		map[string]any{"containerName": "dispatch-token-writer", "condition": "HEALTHY"},
	}, runtime["dependsOn"])
	require.Equal(t, []any{
		map[string]any{"sourceVolume": "nats-token", "containerPath": "/run/envoy-nats-token", "readOnly": true},
		map[string]any{"sourceVolume": "dispatch-token", "containerPath": "/run/envoy-dispatch-token", "readOnly": true},
	}, runtime["mountPoints"])
	for _, row := range []struct{ name, audience, path string }{
		{"nats-token-writer", "envoy-nats", "/run/envoy-nats-token/token"},
		{"dispatch-token-writer", "envoy-dispatch", "/run/envoy-dispatch-token/token"},
	} {
		writer := containers[row.name]
		require.Equal(t, true, writer["essential"])
		require.Equal(t, "0", writer["user"])
		require.Equal(t, []any{"sts", "--audience", row.audience, "--token-file", row.path}, writer["command"])
	}
	explicit := projectAccessRuntime()
	explicit.ProjectAccess.Mode = new("public")
	require.Equal(t, containers, roleContainers(t, explicit))
}

func TestRoleServiceNamedOnlyHasNoAuthorityDependency(t *testing.T) {
	s := projectAccessRuntime()
	s.ProjectAccess = rendering.ProjectAccess{Mode: new("named-only")}
	containers := roleContainers(t, s)
	require.Len(t, containers, 2)
	require.NotContains(t, containers, "dispatch-token-writer")
	require.NotContains(t, containers, "project-access-tailnet")
	require.Equal(t, map[string]string{"ENVOY_ROLE_PROJECT_ACCESS_MODE": "named-only"}, projectAccessEnvironment(containerEnvironment(containers["role-service"])))
	require.Equal(t, []any{map[string]any{"containerName": "nats-token-writer", "condition": "HEALTHY"}}, containers["role-service"]["dependsOn"])
}

func TestRoleServiceTailnetIsAnEssentialTaskLocalClient(t *testing.T) {
	s := projectAccessRuntime()
	s.ProjectAccess.SecurityGroupID = nil
	s.ProjectAccess.Tailnet = &rendering.Tailnet{
		Image: s.Image, Hostname: "role-client", Tags: []string{"tag:role-client"}, SecretArn: "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/role-client",
	}
	containers := roleContainers(t, s)
	require.Len(t, containers, 4)
	sidecar := containers["project-access-tailnet"]
	require.Equal(t, true, sidecar["essential"])
	require.Equal(t, map[string]string{
		"TS_HOSTNAME": "role-client", "TS_USERSPACE": "true", "TS_SOCKS5_SERVER": "127.0.0.1:1055", "TS_ACCEPT_DNS": "false",
		"TS_AUTH_ONCE": "true", "TS_STATE_DIR": "/var/lib/tailscale", "TS_EXTRA_ARGS": "--advertise-tags=tag:role-client",
	}, containerEnvironment(sidecar))
	require.Equal(t, []any{map[string]any{"name": "TS_OAUTH_SECRET", "valueFrom": s.ProjectAccess.Tailnet.SecretArn}}, sidecar["secrets"])
	for _, field := range []string{"portMappings", "linuxParameters", "privileged"} {
		require.NotContains(t, sidecar, field)
	}
	require.Equal(t, map[string]string{
		"ENVOY_ROLE_PROJECT_ACCESS_URL":        "https://dispatch.example",
		"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy-dispatch-token/token",
		"ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL":  "socks5h://127.0.0.1:1055",
	}, projectAccessEnvironment(containerEnvironment(containers["role-service"])))
	require.Equal(t, []any{
		map[string]any{"containerName": "nats-token-writer", "condition": "HEALTHY"},
		map[string]any{"containerName": "dispatch-token-writer", "condition": "HEALTHY"},
	}, containers["role-service"]["dependsOn"])
}

func TestRoleServiceAuthorityRejectsMissingContradictoryAndExplicitEmptyInputs(t *testing.T) {
	for _, row := range []struct {
		name, input string
		edit        func(*rendering.ProjectAccess)
	}{
		{"omitted public configuration", "projectAccessUrl", func(p *rendering.ProjectAccess) { *p = rendering.ProjectAccess{} }},
		{"empty mode", "projectAccessMode", func(p *rendering.ProjectAccess) { p.Mode = new("") }},
		{"unknown mode", "projectAccessMode", func(p *rendering.ProjectAccess) { p.Mode = new("private") }},
		{"missing URL", "projectAccessUrl", func(p *rendering.ProjectAccess) { p.URL = nil }},
		{"HTTP URL", "projectAccessUrl", func(p *rendering.ProjectAccess) { p.URL = new("http://dispatch.example") }},
		{"URL credentials", "projectAccessUrl", func(p *rendering.ProjectAccess) { p.URL = new("https://user:password@dispatch.example") }},
		{"URL empty port", "projectAccessUrl", func(p *rendering.ProjectAccess) { p.URL = new("https://dispatch.example:") }},
		{"URL wrong port", "projectAccessUrl", func(p *rendering.ProjectAccess) { p.URL = new("https://dispatch.example:8443") }},
		{"URL query", "projectAccessUrl", func(p *rendering.ProjectAccess) { p.URL = new("https://dispatch.example?person=") }},
		{"URL fragment", "projectAccessUrl", func(p *rendering.ProjectAccess) { p.URL = new("https://dispatch.example#") }},
		{"missing audience", "projectAccessAudience", func(p *rendering.ProjectAccess) { p.Audience = nil }},
		{"multiple audiences", "projectAccessAudience", func(p *rendering.ProjectAccess) { p.Audience = new("envoy-dispatch,envoy-nats") }},
		{"NATS audience", "projectAccessAudience", func(p *rendering.ProjectAccess) { p.Audience = new("envoy-nats") }},
		{"missing network", "projectAccessSecurityGroupId", func(p *rendering.ProjectAccess) { p.SecurityGroupID = nil }},
		{"empty group", "projectAccessSecurityGroupId", func(p *rendering.ProjectAccess) { p.SecurityGroupID = new("") }},
		{"two networks", "projectAccessTailnet", func(p *rendering.ProjectAccess) { p.Tailnet = &rendering.Tailnet{} }},
		{"partial tailnet", "projectAccessTailnet.image", func(p *rendering.ProjectAccess) { p.SecurityGroupID = nil; p.Tailnet = &rendering.Tailnet{} }},
		{"tailnet missing secret", "projectAccessTailnet.clientSecretArn", func(p *rendering.ProjectAccess) {
			p.SecurityGroupID = nil
			p.Tailnet = &rendering.Tailnet{Image: projectAccessRuntime().Image, Hostname: "role-client", Tags: []string{"tag:role-client"}}
		}},
		{"tailnet missing tags", "projectAccessTailnet.tags", func(p *rendering.ProjectAccess) {
			p.SecurityGroupID = nil
			p.Tailnet = &rendering.Tailnet{Image: projectAccessRuntime().Image, Hostname: "role-client", SecretArn: "arn:example:client"}
		}},
		{"tailnet duplicate tags", "projectAccessTailnet.tags", func(p *rendering.ProjectAccess) {
			p.SecurityGroupID = nil
			p.Tailnet = &rendering.Tailnet{Image: projectAccessRuntime().Image, Hostname: "role-client", SecretArn: "arn:example:client", Tags: []string{"tag:role-client", "tag:role-client"}}
		}},
		{"tailnet bad hostname", "projectAccessTailnet.hostname", func(p *rendering.ProjectAccess) {
			p.SecurityGroupID = nil
			p.Tailnet = &rendering.Tailnet{Image: projectAccessRuntime().Image, Hostname: "role-client.example", SecretArn: "arn:example:client", Tags: []string{"tag:role-client"}}
		}},
		{"named with inputs", "projectAccessUrl", func(p *rendering.ProjectAccess) { p.Mode = new("named-only") }},
		{"named with explicit empty audience", "projectAccessAudience", func(p *rendering.ProjectAccess) {
			*p = rendering.ProjectAccess{Mode: new("named-only"), Audience: new("")}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := projectAccessRuntime()
			row.edit(&s.ProjectAccess)
			_, err := rendering.RoleServiceContainerDefinitions(s)
			require.ErrorContains(t, err, row.input)
		})
	}
}

func TestRoleServicePublicWritersRequireDifferentReceiverAudiences(t *testing.T) {
	s := projectAccessRuntime()
	s.Audience = "envoy-dispatch"
	_, err := rendering.RoleServiceContainerDefinitions(s)
	require.ErrorContains(t, err, "projectAccessAudience")
}
