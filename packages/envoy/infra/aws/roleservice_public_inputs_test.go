package aws_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
)

func TestRoleServicePublicAuthorityRejectsPartialAndContradictoryNetworks(t *testing.T) {
	for _, row := range []struct {
		name, input string
		edit        func(*envoyaws.RoleServiceArgs)
	}{
		{"missing audience", "projectAccessAudience", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessAudience = nil }},
		{"multiple audiences", "projectAccessAudience", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessAudience = new("envoy-dispatch,envoy-nats") }},
		{"shared receiver audience", "projectAccessAudience", func(a *envoyaws.RoleServiceArgs) { a.NatsAudience = "envoy-dispatch" }},
		{"HTTP origin", "projectAccessUrl", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessUrl = pulumi.String("http://dispatch.example") }},
		{"empty origin", "projectAccessUrl", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessUrl = pulumi.String("") }},
		{"empty resolved origin", "projectAccessUrl", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessUrl = pulumi.String("").ToStringOutput() }},
		{"network omitted", "projectAccessSecurityGroupId", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessSecurityGroupId = nil }},
		{"empty network", "projectAccessSecurityGroupId", func(a *envoyaws.RoleServiceArgs) { a.ProjectAccessSecurityGroupId = pulumi.String("") }},
		{"both transports", "projectAccessTailnet", func(a *envoyaws.RoleServiceArgs) {
			a.ProjectAccessTailnet = &envoyaws.RoleServiceProjectAccessTailnetArgs{}
		}},
		{"partial tailnet", "projectAccessTailnet.image", func(a *envoyaws.RoleServiceArgs) {
			a.ProjectAccessSecurityGroupId = nil
			a.ProjectAccessTailnet = &envoyaws.RoleServiceProjectAccessTailnetArgs{}
		}},
		{"tailnet unpinned", "projectAccessTailnet.image", func(a *envoyaws.RoleServiceArgs) {
			a.ProjectAccessSecurityGroupId = nil
			a.ProjectAccessTailnet = &envoyaws.RoleServiceProjectAccessTailnetArgs{Image: "tailscale:latest"}
		}},
		{"tailnet secret omitted", "projectAccessTailnet.clientSecretArn", func(a *envoyaws.RoleServiceArgs) {
			a.ProjectAccessSecurityGroupId = nil
			a.ProjectAccessTailnet = &envoyaws.RoleServiceProjectAccessTailnetArgs{Image: exampleDispatchImage, Hostname: "role-client", Tags: []string{"tag:role-client"}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := publicRoleServiceArgs()
			row.edit(args)
			_, err := runRoleService(t, args)
			requireInputError(t, err, row.input)
		})
	}
}

func TestRoleServiceRuntimeResourceInputsReachTheTask(t *testing.T) {
	args := publicRoleServiceArgs()
	args.Cpu, args.Memory = "2048", "4096"
	children, err := runRoleService(t, args)
	require.NoError(t, err)
	runtime := renderedTaskOf(t, children, "example-roles-task")
	require.Equal(t, "2048", runtime.inputs["cpu"])
	require.Equal(t, "4096", runtime.inputs["memory"])
	provision := renderedTaskOf(t, children, "example-roles-provision-task")
	require.Equal(t, "256", provision.inputs["cpu"])
	require.Equal(t, "512", provision.inputs["memory"])
}
