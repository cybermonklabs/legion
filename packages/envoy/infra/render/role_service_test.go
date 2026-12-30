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

func roleServiceFlags(rest ...string) []string {
	return append([]string{"role-service-containers", "--image", exampleImage, "--nats-url", "nats://example-nats.internal.example:4222",
		"--nats-audience", "envoy-nats", "--nats-service-name", "webhook-listener/example-machine", "--nats-service-name", "dispatch/example-machine",
		"--region", "example-region-1", "--log-group", "/ecs/example-roles"}, rest...)
}

func provisionFlags(rest ...string) []string {
	return append([]string{"role-service-provision-containers", "--image", exampleImage, "--nats-url", "nats://example-nats.internal.example:4222",
		"--region", "example-region-1", "--log-group", "/ecs/example-roles-provision"}, rest...)
}

func TestRoleServiceContainersMatchTheComponent(t *testing.T) {
	const bucketsSeed = placeholderArn + "nats/buckets"
	m := &pulumitest.Mocks{
		ProviderVersions: map[string]string{"aws": awsprovider.Read().Version},
		Computed: func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
			if args.TypeToken == "aws:iam/role:Role" {
				return "", resource.PropertyMap{"name": resource.NewProperty(args.Name), "arn": resource.NewProperty("arn:aws:iam::000000000000:role/" + args.Name)}
			}
			if args.TypeToken == taskDefinitionType {
				return "", resource.PropertyMap{"arn": resource.NewProperty(args.Name + ":1")}
			}
			return "", nil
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
			Image:                exampleImage,
			NatsUrls:             pulumi.StringArray{pulumi.String("nats://example-nats.internal.example:4222")},
			NatsAudience:         "envoy-nats",
			NatsServiceNames:     pulumi.ToStringArray([]string{"webhook-listener/example-machine", "dispatch/example-machine"}),
			TaskRoleArn:          pulumi.String(roleServiceRole),
			HubServiceArn:        pulumi.String("arn:aws:ecs:example-region-1:000000000000:service/example/example-nats"),
			HubFileSystemId:      pulumi.String("fs-example"),
			BrokerServiceName:    pulumi.String("agent-secrets-broker"),
			BucketsSeedSecretArn: pulumi.String(bucketsSeed),
			ClusterArn:           pulumi.String("arn:aws:ecs:example-region-1:000000000000:cluster/example"),
			SubnetIds:            pulumi.StringArray{pulumi.String("subnet-a")},
			SecurityGroupId:      pulumi.String("sg-example"),
			Region:               "example-region-1",
		}, pulumi.Providers(awsp, cmd))
		return err
	}))
	for task, args := range map[string][]string{
		"example-roles-task":           roleServiceFlags(),
		"example-roles-provision-task": provisionFlags("--buckets-seed-secret-arn", bucketsSeed),
	} {
		stdout, stderr, code := run(args...)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, m.Named(t, taskDefinitionType, task).Inputs["containerDefinitions"].StringValue()+"\n", stdout, args[0])
	}
}

func TestRoleServiceContainersRefusals(t *testing.T) {
	requireRefused(t, []refusal{
		{name: "an audience STS cannot take", args: roleServiceFlags("--nats-audience", "envoy nats"), want: "refused: --nats-audience: natsAudience"},
		{name: "a provisioning job with no buckets user's seed", usage: true, args: provisionFlags(), want: "--buckets-seed-secret-arn is required"},
	})
}
