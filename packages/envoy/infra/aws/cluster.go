package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// newCluster registers <name>-cluster, the ECS cluster a component's service runs in when the
// consumer names none, and returns its ARN.
func newCluster(ctx *pulumi.Context, name string, tags pulumi.StringMap, child []pulumi.ResourceOption) (pulumi.StringOutput, error) {
	cluster, err := ecs.NewCluster(ctx, name+"-cluster", &ecs.ClusterArgs{Tags: tags}, child...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	return cluster.Arn, nil
}
