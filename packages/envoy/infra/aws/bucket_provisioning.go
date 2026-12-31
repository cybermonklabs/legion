package aws

import (
	"slices"
	"time"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-command/sdk/go/command/local"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const bucketsContainer = "envoy-buckets"

func checkBucketsSeedARN(value string) error {
	if !natsSeedSecretArnShape.MatchString(value) {
		return core.InputErrorf("bucketsSeedSecretArn", "bucketsSeedSecretArn must be the full Secrets Manager ARN of the bucket operator's seed secret")
	}
	return nil
}

func newListenerBucketProvisioning(ctx *pulumi.Context, name, family string, args *WebhookListenerArgs, place onceTaskPlace,
	logs *cloudwatch.LogGroup, seedARN, executionRole pulumi.StringOutput, tags pulumi.StringMap,
	policies []pulumi.Resource, opts ...pulumi.ResourceOption,
) (*local.Command, error) {
	definitions := pulumi.All(args.NatsUrls.ToStringArrayOutput(), logs.Name, seedARN, place.region).ApplyT(func(v []any) (string, error) {
		urls, logGroup, arn, region := v[0].([]string), v[1].(string), v[2].(string), v[3].(string)
		if _, err := args.environment(urls).Variables(); err != nil {
			return "", err
		}
		return core.PyJSON([]core.Object{{
			{Key: "name", Value: bucketsContainer},
			{Key: "image", Value: args.Image},
			{Key: "essential", Value: true},
			{Key: "entryPoint", Value: []string{core.EnvoyInfraExecutable}},
			{Key: "command", Value: core.CopiedBucketCreateArgs(urls[0], orInt(args.NatsReplicas, 1))},
			{Key: "secrets", Value: []core.Object{secretFrom(core.EnvNATSSeed, arn)}},
			{Key: "logConfiguration", Value: awslogs(logGroup, region, bucketsContainer)},
		}}, core.PyJSONOptions{EnsureASCII: true}), nil
	}).(pulumi.StringOutput)
	task, err := ecs.NewTaskDefinition(ctx, name+"-buckets-task", fargateTask{
		family: family + "-buckets", cpu: "256", memory: "512", executionRoleArn: executionRole,
		containerDefinitions: definitions, tags: tags,
	}.args(), append(slices.Clip(opts), pulumi.DependsOn(policies))...)
	if err != nil {
		return nil, err
	}
	return newRunOnce(ctx, name+"-buckets-create", place, task, logs,
		onceTask{containerName: bucketsContainer, waitMinutes: int(core.BucketProvisioningTimeout / time.Minute)},
		"15m", pulumi.Array{task.Arn, args.NatsServiceArn}, append(slices.Clip(opts), dependsOnInput(args.NatsServiceArn))...)
}
