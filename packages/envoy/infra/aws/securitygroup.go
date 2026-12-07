package aws

import (
	"strconv"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// newTaskSecurityGroup registers <name>-sg in vpcId, a task's group, and its rules, each a
// SecurityGroupRule of its own: <name>-sg-ingress-<port>, TCP on each of ports from vpcCidr alone,
// and <name>-sg-egress, any traffic to any IPv4 address, which the task needs for its image pulls,
// its logs and the tailnet. The rules are resources of their own rather than the group's inline
// blocks, so a component may add a rule to the group, as NatsService's NFS egress does, without
// the two forms fighting over it. It returns the group's id.
func newTaskSecurityGroup(ctx *pulumi.Context, name, description string, vpcId, vpcCidr pulumi.StringInput, ports []int,
	tags pulumi.StringMap, child []pulumi.ResourceOption,
) (pulumi.StringOutput, error) {
	group, err := ec2.NewSecurityGroup(ctx, name+"-sg", &ec2.SecurityGroupArgs{
		VpcId:       vpcId,
		Description: pulumi.String(description),
		Tags:        tags,
	}, child...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	for _, port := range ports {
		if _, err := ec2.NewSecurityGroupRule(ctx, name+"-sg-ingress-"+strconv.Itoa(port), &ec2.SecurityGroupRuleArgs{
			Type:            pulumi.String("ingress"),
			SecurityGroupId: group.ID(),
			Protocol:        pulumi.String("tcp"),
			FromPort:        pulumi.Int(port),
			ToPort:          pulumi.Int(port),
			CidrBlocks:      pulumi.StringArray{vpcCidr},
		}, child...); err != nil {
			return pulumi.StringOutput{}, err
		}
	}
	if _, err := ec2.NewSecurityGroupRule(ctx, name+"-sg-egress", &ec2.SecurityGroupRuleArgs{
		Type:            pulumi.String("egress"),
		SecurityGroupId: group.ID(),
		Protocol:        pulumi.String("-1"),
		FromPort:        pulumi.Int(0),
		ToPort:          pulumi.Int(0),
		CidrBlocks:      pulumi.StringArray{pulumi.String("0.0.0.0/0")},
	}, child...); err != nil {
		return pulumi.StringOutput{}, err
	}
	return group.ID().ToStringOutput(), nil
}
