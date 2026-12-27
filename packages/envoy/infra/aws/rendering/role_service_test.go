package rendering_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

func TestRoleServiceContainerDefinitionsRenderRuntimeAndWriter(t *testing.T) {
	address := rendering.AuthorityServiceAddress("authority.internal")
	require.Equal(t, "postgres://role_generation_service@authority.internal:5432/role_generation?sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem", address)
	raw, err := rendering.RoleServiceContainerDefinitions(rendering.RoleService{
		Image:    "example.registry/envoy@sha256:0000000000000000000000000000000000000000000000000000000000000000",
		Audience: "envoy-nats", NatsURLs: []string{"nats://hub-a:4222", "nats://hub-b:4222"},
		AuthorityAddress: address, LogGroup: "/ecs/roles", Region: "us-west-2",
		ProjectAccess: rendering.ProjectAccess{Mode: new("named-only")},
	})
	require.NoError(t, err)
	var list []map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &list))
	require.Len(t, list, 2)
	require.Equal(t, rendering.RoleServiceContainerName, list[0]["name"])
	require.Equal(t, []any{"/usr/local/bin/envoy-role-service"}, list[0]["entryPoint"])
	require.Equal(t, rendering.NatsTokenWriterName, list[1]["name"])
	require.Equal(t, true, list[1]["essential"])
	env := map[string]string{}
	for _, entry := range list[0]["environment"].([]any) {
		pair := entry.(map[string]any)
		env[pair["name"].(string)] = pair["value"].(string)
	}
	require.Equal(t, "nats://hub-a:4222,nats://hub-b:4222", env["NATS_URLS"])
	require.Equal(t, rendering.NatsTokenFile, env["NATS_SERVICE_TOKEN_FILE"])
	require.Equal(t, "1", env["ENVOY_ALLOW_REMOTE_NATS"])
	require.Equal(t, []any{"CMD-SHELL", "curl -sf http://127.0.0.1:9040/healthz || exit 1"}, list[0]["healthCheck"].(map[string]any)["command"])
	require.Equal(t, address, env["ENVOY_ROLE_GENERATION_OBJECT"])
	require.Equal(t, ":9040", env["ENVOY_ROLE_LISTEN_ADDR"])
	require.Equal(t, "false", env["ENVOY_ROLE_FIRST_USE_MOVES"])
	require.Equal(t, "named-only", env["ENVOY_ROLE_PROJECT_ACCESS_MODE"])
	for _, name := range []string{"URL", "TOKEN_FILE", "PROXY_URL", "SOCKET"} {
		require.NotContains(t, env, "ENVOY_ROLE_PROJECT_ACCESS_"+name)
	}
	require.Equal(t, "us-west-2", env["AWS_REGION"])
}

func TestRoleServiceContainerDefinitionsRefuseInvalidSettings(t *testing.T) {
	base := rendering.RoleService{
		Image:    "example.registry/envoy@sha256:0000000000000000000000000000000000000000000000000000000000000000",
		Audience: "envoy-nats", NatsURLs: []string{"nats://hub:4222"},
		AuthorityAddress: "postgres://role_generation_service@authority:5432/role_generation?sslmode=verify-full",
		LogGroup:         "/ecs/roles", Region: "us-west-2",
		ProjectAccess: rendering.ProjectAccess{Mode: new("named-only")},
	}
	for _, row := range []struct {
		name  string
		input string
		edit  func(*rendering.RoleService)
	}{
		{"empty servers", "natsUrls", func(s *rendering.RoleService) { s.NatsURLs = nil }},
		{"blank server", "natsUrls", func(s *rendering.RoleService) { s.NatsURLs = []string{" "} }},
		{"bad audience", "natsAudience", func(s *rendering.RoleService) { s.Audience = "bad audience" }},
		{"bad authority scheme", "authorityAddress", func(s *rendering.RoleService) { s.AuthorityAddress = "http://authority" }},
		{"password in authority", "authorityAddress", func(s *rendering.RoleService) { s.AuthorityAddress = "postgres://u:example@authority/db" }},
		{"line break in authority", "authorityAddress", func(s *rendering.RoleService) { s.AuthorityAddress += "\n" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			candidate := base
			row.edit(&candidate)
			_, err := rendering.RoleServiceContainerDefinitions(candidate)
			require.Error(t, err)
			require.Contains(t, err.Error(), row.input)
		})
	}
}

func TestNatsServicesSettingPermitsRoleServicePairAloneToShareOneRole(t *testing.T) {
	const (
		listener  = "arn:aws:iam::000000000000:role/envoy/example-listener"
		dispatch  = "arn:aws:iam::000000000000:role/envoy/example-dispatch"
		provision = "arn:aws:iam::000000000000:role/envoy/example-provision"
		runtime   = "arn:aws:iam::000000000000:role/envoy/example-role-service"
	)
	setting, err := rendering.NatsServicesSetting([]rendering.NatsService{
		{Kind: "listener", MachineID: "example-machine", RoleArn: listener},
		{Kind: "dispatch", MachineID: "example-machine", RoleArn: dispatch},
		{Kind: "topology", RoleArn: provision},
		{Kind: "role-service-rpc", RoleArn: runtime},
		{Kind: "role-service-storage", RoleArn: runtime},
	})
	require.NoError(t, err)
	require.Equal(t,
		"listener/example-machine/*="+listener+" dispatch/example-machine/*="+dispatch+
			" topology/-/*="+provision+" role-service-rpc/-/*="+runtime+" role-service-storage/-/*="+runtime,
		setting)

	for _, row := range []struct {
		name     string
		services []rendering.NatsService
		want     string
	}{
		{
			name: "two role-service-rpc entries share one role",
			services: []rendering.NatsService{
				{Kind: "role-service-rpc", RoleArn: runtime},
				{Kind: "role-service-rpc", RoleArn: runtime},
			},
			want: "natsServices[1] names the role natsServices[0] names",
		},
		{
			name: "role-service-rpc shares a role with topology",
			services: []rendering.NatsService{
				{Kind: "topology", RoleArn: provision},
				{Kind: "role-service-rpc", RoleArn: provision},
			},
			want: "natsServices[1] names the role natsServices[0] names",
		},
		{
			name: "third service shares the role-service pair's role",
			services: []rendering.NatsService{
				{Kind: "role-service-rpc", RoleArn: runtime},
				{Kind: "role-service-storage", RoleArn: runtime},
				{Kind: "topology", RoleArn: runtime},
			},
			want: "natsServices[2] names the role natsServices[0] names",
		},
		{
			name: "role-service-rpc names a machine id",
			services: []rendering.NatsService{
				{Kind: "role-service-rpc", MachineID: "example-machine", RoleArn: runtime},
			},
			want: "takes none",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := rendering.NatsServicesSetting(row.services)
			require.ErrorContains(t, err, row.want)
		})
	}
}
