package aws

import (
	"errors"
	"maps"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

func childOptions(comp pulumi.Resource, adopt bool) []pulumi.ResourceOption {
	child := []pulumi.ResourceOption{pulumi.Parent(comp)}
	if adopt {
		child = append(child, pulumi.Aliases([]pulumi.Alias{{NoParent: pulumi.Bool(true)}}))
	}
	return child
}

func refuseServiceTag(baseTags map[string]string) error {
	if _, ok := baseTags["service"]; ok {
		return errors.New(`baseTags holds "service", which the component sets on each child`)
	}
	return nil
}

func serviceTags(baseTags map[string]string, service string) pulumi.StringMap {
	tags := map[string]string{"service": service}
	maps.Copy(tags, baseTags)
	return pulumi.ToStringMap(tags)
}

func newLogGroup(ctx *pulumi.Context, logical, groupName string, retentionDays int, tags pulumi.StringMap,
	child []pulumi.ResourceOption,
) (*cloudwatch.LogGroup, error) {
	return cloudwatch.NewLogGroup(ctx, logical, &cloudwatch.LogGroupArgs{
		Name:            pulumi.String(groupName),
		RetentionInDays: pulumi.Int(retentionDays),
		Tags:            tags,
	}, child...)
}

type fargateTask struct {
	family, cpu, memory           string
	executionRoleArn, taskRoleArn pulumi.StringInput
	containerDefinitions          pulumi.StringOutput
	tags                          pulumi.StringMap
}

func (t fargateTask) args() *ecs.TaskDefinitionArgs {
	return &ecs.TaskDefinitionArgs{
		Family:                  pulumi.String(t.family),
		Cpu:                     pulumi.String(t.cpu),
		Memory:                  pulumi.String(t.memory),
		NetworkMode:             pulumi.String("awsvpc"),
		RequiresCompatibilities: pulumi.StringArray{pulumi.String("FARGATE")},
		ExecutionRoleArn:        t.executionRoleArn,
		TaskRoleArn:             t.taskRoleArn,
		ContainerDefinitions:    t.containerDefinitions,
		Tags:                    t.tags,
	}
}

const defaultLogRetentionDays = 30

func orInt(v *int, def int) int {
	if v == nil {
		return def
	}
	return *v
}

func checkBothOrNeither(a string, aGiven bool, b string, bGiven bool) error {
	switch {
	case aGiven && !bGiven:
		return core.InputErrorf(b, "%s is required with %s: give both, or neither for the component's own", b, a)
	case bGiven && !aGiven:
		return core.InputErrorf(a, "%s is required with %s: give both, or neither for the component's own", a, b)
	}
	return nil
}

func resolveRegion(ctx *pulumi.Context, given string, invoke pulumi.InvokeOption) pulumi.StringOutput {
	if given != "" {
		return pulumi.String(given).ToStringOutput()
	}
	return awssdk.GetRegionOutput(ctx, awssdk.GetRegionOutputArgs{}, invoke).Region()
}
