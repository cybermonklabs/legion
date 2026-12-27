package render_test

import (
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-command/sdk/go/command"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	awsprovider "github.com/sjawhar/envoy/infra/aws-provider"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func roleRuntimeFlags(rest ...string) []string {
	return append([]string{"role-service-containers", "--image", exampleImage,
		"--nats-url", "nats://hub:4222", "--nats-audience", "envoy-nats",
		"--authority-address", "postgres://role_generation_service@authority:5432/role_generation?sslmode=verify-full",
		"--region", "us-west-2", "--log-group", "/ecs/roles", "--project-access-mode", "named-only"}, rest...)
}

func TestRoleServiceContainersRunProductionWithTheirOwnWriter(t *testing.T) {
	containers := renderedContainers(t, roleRuntimeFlags()...)
	require.Len(t, containers, 2)
	service := containers["role-service"]
	require.Equal(t, []any{"/usr/local/bin/envoy-role-service"}, service["entryPoint"])
	require.Equal(t, exampleImage, service["image"])
	require.Equal(t, map[string]string{
		"AWS_REGION":                     "us-west-2",
		"NATS_URLS":                      "nats://hub:4222",
		"NATS_SERVICE_TOKEN_FILE":        "/run/envoy-nats-token/token",
		"ENVOY_ALLOW_REMOTE_NATS":        "1",
		"ENVOY_ROLE_GENERATION_OBJECT":   "postgres://role_generation_service@authority:5432/role_generation?sslmode=verify-full",
		"ENVOY_ROLE_LISTEN_ADDR":         ":9040",
		"ENVOY_ROLE_FIRST_USE_MOVES":     "false",
		"ENVOY_ROLE_PROJECT_ACCESS_MODE": "named-only",
	}, envOf(service))
	require.Equal(t, []any{map[string]any{"containerName": "nats-token-writer", "condition": "HEALTHY"}}, service["dependsOn"])
	require.Equal(t, []any{map[string]any{"sourceVolume": "nats-token", "containerPath": "/run/envoy-nats-token", "readOnly": true}}, service["mountPoints"])
	require.Equal(t, []any{map[string]any{"containerPort": float64(9040), "protocol": "tcp"}}, service["portMappings"])
	require.Equal(t, []any{"CMD-SHELL", "curl -sf http://127.0.0.1:9040/healthz || exit 1"}, service["healthCheck"].(map[string]any)["command"])
	require.NotContains(t, service, "secrets")
	writer := containers["nats-token-writer"]
	require.Equal(t, true, writer["essential"])
	require.Equal(t, "0", writer["user"])
	require.Equal(t, []any{"sts", "--audience", "envoy-nats", "--token-file", "/run/envoy-nats-token/token"}, writer["command"])
}

func TestRoleServiceContainersRefuseInvalidRuntimeInputs(t *testing.T) {
	for _, row := range []struct{ name, flag, value string }{
		{"missing authority", "authority-address", ""},
		{"unrecognized backend", "authority-address", "http://authority"},
		{"inline password", "authority-address", "postgres://role_generation_service:example@authority/role_generation"},
		{"line break", "authority-address", "postgres://authority/role_generation\n"},
		{"empty audience", "nats-audience", ""},
		{"empty image", "image", ""},
		{"line break in image", "image", "example.registry/envoy\n"},
		{"empty server", "nats-url", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, stderr, code := run(roleRuntimeFlags("--"+row.flag, row.value)...)
			require.Equal(t, 2, code)
			require.Contains(t, stderr, "--"+row.flag)
		})
	}
}

func TestRoleServiceContainersMatchTheComponent(t *testing.T) {
	const (
		authorityHost = "example.cluster-test.example-region-1.rds.amazonaws.com"
		authorityAddr = "postgres://role_generation_service@" + authorityHost + ":5432/role_generation?sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem"
		provisionRole = "arn:aws:iam::000000000000:role/envoy/example-provision-task"
		runtimeRole   = "arn:aws:iam::000000000000:role/envoy/example-role-service-task"
	)
	m := &pulumitest.Mocks{
		ProviderVersions: map[string]string{"aws": awsprovider.Read().Version},
		Computed: func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
			switch args.TypeToken {
			case "aws:iam/role:Role":
				return "", resource.PropertyMap{
					"arn":  resource.NewProperty("arn:aws:iam::000000000000:role/" + args.Name),
					"name": resource.NewProperty(args.Name + "-autonamed"),
				}
			case taskDefinitionType:
				return "", resource.PropertyMap{"arn": resource.NewProperty("arn:aws:ecs:example-region-1:000000000000:task-definition/" + args.Name + ":1")}
			}
			return "", nil
		},
		CallResult: func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
			if args.Token == "aws:index/getCallerIdentity:getCallerIdentity" {
				return resource.PropertyMap{"accountId": resource.NewProperty("000000000000")}, nil
			}
			return args.Args, nil
		},
	}
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		awsp, err := aws.NewProvider(ctx, "example-aws", &aws.ProviderArgs{Region: pulumi.String("example-region-1")})
		if err != nil {
			return err
		}
		cmd, err := command.NewProvider(ctx, "example-command", nil)
		if err != nil {
			return err
		}
		_, err = envoyaws.NewRoleService(ctx, "example-roles", &envoyaws.RoleServiceArgs{
			Image:                    exampleImage,
			NatsUrls:                 pulumi.StringArray{pulumi.String("nats://example-nats.internal.example:4222")},
			NatsAudience:             "envoy-nats",
			ProjectAccessMode:        new("named-only"),
			BrokerReleaseImage:       pulumi.String(exampleImage),
			BrokerServiceRevision:    pulumi.String("broker/task-definition:7"),
			HubServiceRevision:       pulumi.String("hub/task-definition:7"),
			HubAuthConfig:            pulumi.String("authorization { users: [] }"),
			TaskRoleArn:              pulumi.String(runtimeRole),
			ProvisionTaskRoleArn:     pulumi.String(provisionRole),
			AuthorityEndpoint:        pulumi.String(authorityHost),
			AuthorityResourceId:      pulumi.String("cluster-ABC"),
			AuthoritySecurityGroupId: pulumi.String("sg-authority"),
			HubFileSystemId:          pulumi.String("fs-example"),
			BucketsSeedSecretArn:     pulumi.String(placeholderArn + "nats/buckets"),
			ClusterArn:               pulumi.String("arn:aws:ecs:example-region-1:000000000000:cluster/example"),
			SubnetIds:                []pulumi.StringInput{pulumi.String("subnet-a")},
			SecurityGroupId:          pulumi.String("sg-example"),
			Region:                   "example-region-1",
		}, pulumi.Providers(awsp, cmd))
		return err
	}))
	runtimeDefs := m.Named(t, taskDefinitionType, "example-roles-task").Inputs["containerDefinitions"].StringValue()
	require.NotEmpty(t, runtimeDefs)
	stdout, stderr, code := run("role-service-containers",
		"--image", exampleImage,
		"--nats-url", "nats://example-nats.internal.example:4222",
		"--nats-audience", "envoy-nats",
		"--authority-address", authorityAddr,
		"--project-access-mode", "named-only",
		"--region", "example-region-1",
		"--log-group", "/ecs/example-roles")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, runtimeDefs+"\n", stdout)
}

func TestSecretsBrokerContainersPermitRoleServicePairSharingOneRole(t *testing.T) {
	const runtimeRole = "arn:aws:iam::000000000000:role/envoy/example-role-service-task"
	containers := renderedContainers(t, brokerFlags(natsFlags(
		"listener/example-machine="+listenerRole,
		"topology/-="+provisionRole,
		"role-service-rpc/-="+runtimeRole,
		"role-service-storage/-="+runtimeRole,
	)...)...)
	env := envOf(containers["agent-secrets-broker"])
	require.Equal(t,
		"listener/example-machine/*="+listenerRole+" topology/-/*="+provisionRole+
			" role-service-rpc/-/*="+runtimeRole+" role-service-storage/-/*="+runtimeRole,
		env["BROKER_NATS_SERVICES"])

	requireRefused(t, []refusal{
		{
			name: "role-service-rpc shares role with topology",
			args: brokerFlags(natsFlags("topology/-="+provisionRole, "role-service-rpc/-="+provisionRole)...),
			want: "refused: --nats-service: natsServices[1] names the role natsServices[0] names",
		},
		{
			name: "role-service-rpc given twice with same role",
			args: brokerFlags(natsFlags("role-service-rpc/-="+runtimeRole, "role-service-rpc/-="+runtimeRole)...),
			want: "refused: --nats-service: natsServices[1] names the role natsServices[0] names",
		},
	})
}
