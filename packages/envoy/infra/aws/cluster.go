package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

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
