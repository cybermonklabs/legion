package aws

import (
	"errors"
	"maps"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// The parts both AWS components register identically: each child's options, its tags, the log
// group and the Fargate task definition's base. What differs between the services (their
// deployment policy, Cloud Map health check and volumes) stays in each component.

// childOptions are the options of each of comp's children: comp as the parent and, with adopt,
// an alias that takes over the root-level resource of the child's own name and type.
func childOptions(comp pulumi.Resource, adopt bool) []pulumi.ResourceOption {
	child := []pulumi.ResourceOption{pulumi.Parent(comp)}
	if adopt {
		child = append(child, pulumi.Aliases([]pulumi.Alias{{NoParent: pulumi.Bool(true)}}))
	}
	return child
}

// disableExec rolls existing tasks when Exec is disabled on an existing service.
func disableExec(service *ecs.ServiceArgs, enabled bool) {
	if !enabled {
		service.ForceNewDeployment = pulumi.Bool(true)
		service.Triggers = pulumi.StringMap{"ecsExec": pulumi.String("false")}
	}
}

// refuseServiceTag refuses baseTags holding service, which serviceTags sets on each child.
func refuseServiceTag(baseTags map[string]string) error {
	if _, ok := baseTags["service"]; ok {
		return errors.New(`baseTags holds "service", which the component sets on each child`)
	}
	return nil
}

// serviceTags are a child's tags: baseTags, which refuseServiceTag has passed, and service.
func serviceTags(baseTags map[string]string, service string) pulumi.StringMap {
	tags := map[string]string{"service": service}
	maps.Copy(tags, baseTags)
	return pulumi.ToStringMap(tags)
}

// newLogGroup registers logical, the log group groupName kept retentionDays days.
func newLogGroup(ctx *pulumi.Context, logical, groupName string, retentionDays int, tags pulumi.StringMap,
	child []pulumi.ResourceOption,
) (*cloudwatch.LogGroup, error) {
	return cloudwatch.NewLogGroup(ctx, logical, &cloudwatch.LogGroupArgs{
		Name:            pulumi.String(groupName),
		RetentionInDays: pulumi.Int(retentionDays),
		Tags:            tags,
	}, child...)
}

// fargateTask is what a component's Fargate task definition is made of.
type fargateTask struct {
	family, cpu, memory           string
	executionRoleArn, taskRoleArn pulumi.StringInput
	containerDefinitions          pulumi.StringOutput
	tags                          pulumi.StringMap
}

// args returns the task definition's arguments: one awsvpc task on Fargate. A component adds what
// only it has, such as volumes.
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

// defaultLogRetentionDays is how long a component's log group keeps its logs when the consumer sets
// no retention.
const defaultLogRetentionDays = 30

// orInt is *v, or def when v is nil.
func orInt(v *int, def int) int {
	if v == nil {
		return def
	}
	return *v
}

// checkBothOrNeither refuses one of two inputs that come together given without the other, naming
// the missing one.
func checkBothOrNeither(a string, aGiven bool, b string, bGiven bool) error {
	switch {
	case aGiven && !bGiven:
		return core.InputErrorf(b, "%s is required with %s: give both, or neither for the component's own", b, a)
	case bGiven && !aGiven:
		return core.InputErrorf(a, "%s is required with %s: give both, or neither for the component's own", a, b)
	}
	return nil
}

// resolveRegion is the region the consumer gives, or, when it gives none, the region of the aws
// provider the component was given, read through it: invoke carries the component, whose providers
// the read takes.
func resolveRegion(ctx *pulumi.Context, given string, invoke pulumi.InvokeOption) pulumi.StringOutput {
	if given != "" {
		return pulumi.String(given).ToStringOutput()
	}
	return awssdk.GetRegionOutput(ctx, awssdk.GetRegionOutputArgs{}, invoke).Region()
}
