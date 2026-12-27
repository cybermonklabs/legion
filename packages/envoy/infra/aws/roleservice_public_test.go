package aws_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
)

func publicRoleServiceArgs() *envoyaws.RoleServiceArgs {
	args := exampleRoleServiceArgs()
	args.ProjectAccessMode = nil
	args.ProjectAccessUrl = pulumi.String("https://dispatch.internal.example")
	args.ProjectAccessAudience = new("envoy-dispatch")
	args.ProjectAccessSecurityGroupId = pulumi.String("sg-dispatch-frontdoor")
	return args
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

func TestRoleServicePublicAuthorityUsesNarrowHTTPSAndSeparateCredentials(t *testing.T) {
	children, err := runRoleService(t, publicRoleServiceArgs())
	require.NoError(t, err)
	runtime := renderedTaskOf(t, children, "example-roles-task")
	require.ElementsMatch(t, []string{"nats-token", "dispatch-token"}, runtime.volumes())
	require.Len(t, runtime.containers, 3)
	require.Equal(t, "512", runtime.inputs["cpu"])
	require.Equal(t, "1024", runtime.inputs["memory"])
	require.Equal(t, map[string]string{
		"ENVOY_ROLE_PROJECT_ACCESS_URL":        "https://dispatch.internal.example",
		"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy-dispatch-token/token",
	}, projectAccessEnvironment(runtime.env("role-service")))
	require.NotContains(t, runtime.containers, "project-access-tailnet")
	require.Equal(t, []any{"sts", "--audience", "envoy-dispatch", "--token-file", "/run/envoy-dispatch-token/token"}, runtime.containers["dispatch-token-writer"]["command"])
	require.Equal(t, true, mountsOf(runtime.containers["role-service"])["dispatch-token"]["readOnly"])
	require.Equal(t, false, mountsOf(runtime.containers["dispatch-token-writer"])["dispatch-token"]["readOnly"])
	require.Equal(t, []any{
		map[string]any{"containerName": "nats-token-writer", "condition": "HEALTHY"},
		map[string]any{"containerName": "dispatch-token-writer", "condition": "HEALTHY"},
	}, runtime.containers["role-service"]["dependsOn"])
	role, policy := identityPolicyOf(t, children, "example-roles-dispatch-sts-identity-token")
	require.Equal(t, "example-role-service-task", role)
	requireTheCalloutsAudienceAlone(t, policy, "envoy-dispatch")
	_, natsPolicy := identityPolicyOf(t, children, "example-roles-sts-identity-token")
	requireTheCalloutsAudienceAlone(t, natsPolicy, "envoy-nats")
	for _, row := range []struct{ name, direction, group, source string }{
		{"example-roles-project-access-ingress-task", "ingress", "sg-dispatch-frontdoor", "sg-example"},
		{"example-roles-task-egress-project-access", "egress", "sg-example", "sg-dispatch-frontdoor"},
	} {
		rule := inputsOf(t, children, row.name)
		require.Equal(t, row.direction, rule["type"])
		require.Equal(t, row.group, rule["securityGroupId"])
		require.Equal(t, row.source, rule["sourceSecurityGroupId"])
		require.Equal(t, 443.0, rule["fromPort"])
		require.Equal(t, 443.0, rule["toPort"])
		require.Equal(t, "tcp", rule["protocol"])
		require.NotContains(t, rule, "cidrBlocks")
	}
	waits := strings.Join(children["example-roles-service"].RPC.GetDependencies(), " ")
	require.Contains(t, waits, "::example-roles-project-access-ingress-task")
	require.Contains(t, waits, "::example-roles-task-egress-project-access")
	require.NotContains(t, strings.Join(children["example-roles-provision"].RPC.GetDependencies(), " "), "::example-roles-service")
	provision := renderedTaskOf(t, children, "example-roles-provision-task")
	require.NotContains(t, provision.containers, "dispatch-token-writer")
	require.NotContains(t, provision.volumes(), "dispatch-token")
}

func TestRoleServiceNamedOnlyHasNoDispatchResources(t *testing.T) {
	children, err := runRoleService(t, exampleRoleServiceArgs())
	require.NoError(t, err)
	runtime := renderedTaskOf(t, children, "example-roles-task")
	require.Len(t, runtime.containers, 2)
	require.Equal(t, []string{"nats-token"}, runtime.volumes())
	require.Equal(t, "256", runtime.inputs["cpu"])
	require.Equal(t, "512", runtime.inputs["memory"])
	require.Equal(t, map[string]string{"ENVOY_ROLE_PROJECT_ACCESS_MODE": "named-only"}, projectAccessEnvironment(runtime.env("role-service")))
	for _, name := range []string{"example-roles-dispatch-sts-identity-token", "example-roles-execution-project-access-oauth-read", "example-roles-project-access-ingress-task", "example-roles-task-egress-project-access"} {
		require.NotContains(t, children, name)
	}
}

func TestRoleServiceTailnetClientReadsOnlyItsOwnSecret(t *testing.T) {
	args := publicRoleServiceArgs()
	args.ProjectAccessSecurityGroupId = nil
	const clientSecret = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/roles/tailnet-client"
	args.ProjectAccessTailnet = &envoyaws.RoleServiceProjectAccessTailnetArgs{
		Image: exampleDispatchImage, ClientSecretArn: pulumi.String(clientSecret), Tags: []string{"tag:role-client"}, Hostname: "role-client",
	}
	children, err := runRoleService(t, args)
	require.NoError(t, err)
	runtime := renderedTaskOf(t, children, "example-roles-task")
	require.Len(t, runtime.containers, 4)
	require.Equal(t, "1024", runtime.inputs["cpu"])
	require.Equal(t, "2048", runtime.inputs["memory"])
	require.Equal(t, map[string]string{
		"ENVOY_ROLE_PROJECT_ACCESS_URL":        "https://dispatch.internal.example",
		"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy-dispatch-token/token",
		"ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL":  "socks5h://127.0.0.1:1055",
	}, projectAccessEnvironment(runtime.env("role-service")))
	require.NotContains(t, runtime.env("role-service"), "HTTPS_PROXY")
	sidecar := runtime.containers["project-access-tailnet"]
	require.Equal(t, true, sidecar["essential"])
	require.NotContains(t, sidecar, "portMappings")
	require.NotContains(t, sidecar, "linuxParameters")
	require.NotContains(t, runtime.env("project-access-tailnet"), "TS_SERVE_CONFIG")
	require.Equal(t, "true", runtime.env("project-access-tailnet")["TS_USERSPACE"])
	require.Equal(t, "false", runtime.env("project-access-tailnet")["TS_ACCEPT_DNS"])
	require.Equal(t, "127.0.0.1:1055", runtime.env("project-access-tailnet")["TS_SOCKS5_SERVER"])
	require.Equal(t, []any{map[string]any{"name": "TS_OAUTH_SECRET", "valueFrom": clientSecret}}, sidecar["secrets"])
	role, statement := identityPolicyOf(t, children, "example-roles-execution-project-access-oauth-read")
	require.Equal(t, "example-roles-execution-role-autonamed", role)
	require.Equal(t, []any{"secretsmanager:GetSecretValue"}, statement["Action"])
	require.Equal(t, clientSecret, statement["Resource"])
	for name, child := range children {
		if child.Type == "aws:iam/rolePolicy:RolePolicy" && name != "example-roles-execution-project-access-oauth-read" {
			require.NotContains(t, child.Inputs["policy"].StringValue(), clientSecret, name)
		}
		if child.Type == "aws:efs/fileSystem:FileSystem" {
			t.Fatalf("client-only state must not create a file system: %s", name)
		}
	}
	require.NotContains(t, children, "example-roles-project-access-ingress-task")
	require.NotContains(t, children, "example-roles-task-egress-project-access")
}

func TestRoleServiceRefusesPublicInputPresenceAndReleaseMismatch(t *testing.T) {
	for _, row := range []struct {
		name, input string
		edit        func(*envoyaws.RoleServiceArgs)
	}{
		{"public omission", "projectAccessUrl", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessMode = nil }},
		{"explicit empty mode", "projectAccessMode", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessMode = new("") }},
		{"unknown mode", "projectAccessMode", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessMode = new("other") }},
		{"named URL supplied empty", "projectAccessUrl", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessUrl = pulumi.String("") }},
		{"named audience supplied empty", "projectAccessAudience", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessAudience = new("") }},
		{"named network supplied", "projectAccessSecurityGroupId", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessSecurityGroupId = pulumi.String("sg-dispatch") }},
		{"broker release absent", "brokerReleaseImage", func(a *envoyaws.RoleServiceArgs) { a.BrokerReleaseImage = nil }},
		{"broker mismatch", "brokerReleaseImage", func(a *envoyaws.RoleServiceArgs) {
			a.BrokerReleaseImage = pulumi.String("example.registry/envoy@sha256:" + strings.Repeat("1", 64))
		}},
		{"broker output mismatch", "brokerReleaseImage", func(a *envoyaws.RoleServiceArgs) {
			a.BrokerReleaseImage = pulumi.String("example.registry/envoy@sha256:" + strings.Repeat("1", 64)).ToStringOutput()
		}},
		{"broker revision absent", "brokerServiceRevision", func(a *envoyaws.RoleServiceArgs) { a.BrokerServiceRevision = nil }},
		{"hub revision absent", "hubServiceRevision", func(a *envoyaws.RoleServiceArgs) { a.HubServiceRevision = nil }},
		{"hub not steady", "hubServiceRevision", func(a *envoyaws.RoleServiceArgs) { a.HubServiceRevision = pulumi.String("") }},
		{"hub config absent", "hubAuthConfig", func(a *envoyaws.RoleServiceArgs) { a.HubAuthConfig = nil }},
		{"hub config empty", "hubAuthConfig", func(a *envoyaws.RoleServiceArgs) { a.HubAuthConfig = pulumi.String("") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := exampleRoleServiceArgs()
			row.edit(args)
			_, err := runRoleService(t, args)
			requireInputError(t, err, row.input)
		})
	}
}
