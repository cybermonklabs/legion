package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// resolveCluster returns the ARN the consumer names, or, when it names none, registers
// <name>-cluster, the ECS cluster a component's service runs in, and returns its ARN.
func resolveCluster(ctx *pulumi.Context, name string, arn pulumi.StringInput, tags pulumi.StringMap,
	child []pulumi.ResourceOption,
) (pulumi.StringOutput, error) {
	if arn != nil {
		return arn.ToStringOutput(), nil
	}
	cluster, err := ecs.NewCluster(ctx, name+"-cluster", &ecs.ClusterArgs{Tags: tags}, child...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	return cluster.Arn, nil
}
