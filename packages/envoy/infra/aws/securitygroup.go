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
// the two forms fighting over it. It returns the group's id and its rules: the provider takes the
// group's own allow-all egress away as it creates the group (pulumi-aws's SecurityGroup, "this
// resource will delete the default egress rule"), so a task that starts before <name>-sg-egress
// exists has no egress at all, and a service on a group this made waits for these rules.
func newTaskSecurityGroup(ctx *pulumi.Context, name, description string, vpcId, vpcCidr pulumi.StringInput, ports []int,
	tags pulumi.StringMap, child []pulumi.ResourceOption,
) (pulumi.StringOutput, []pulumi.Resource, error) {
	group, err := ec2.NewSecurityGroup(ctx, name+"-sg", &ec2.SecurityGroupArgs{
		VpcId:       vpcId,
		Description: pulumi.String(description),
		Tags:        tags,
	}, child...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	rules := make([]pulumi.Resource, 0, len(ports)+1)
	for _, port := range ports {
		ingress, err := ec2.NewSecurityGroupRule(ctx, name+"-sg-ingress-"+strconv.Itoa(port), &ec2.SecurityGroupRuleArgs{
			Type:            pulumi.String("ingress"),
			SecurityGroupId: group.ID(),
			Protocol:        pulumi.String("tcp"),
			FromPort:        pulumi.Int(port),
			ToPort:          pulumi.Int(port),
			CidrBlocks:      pulumi.StringArray{vpcCidr},
		}, child...)
		if err != nil {
			return pulumi.StringOutput{}, nil, err
		}
		rules = append(rules, ingress)
	}
	egress, err := ec2.NewSecurityGroupRule(ctx, name+"-sg-egress", &ec2.SecurityGroupRuleArgs{
		Type:            pulumi.String("egress"),
		SecurityGroupId: group.ID(),
		Protocol:        pulumi.String("-1"),
		FromPort:        pulumi.Int(0),
		ToPort:          pulumi.Int(0),
		CidrBlocks:      pulumi.StringArray{pulumi.String("0.0.0.0/0")},
	}, child...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	return group.ID().ToStringOutput(), append(rules, egress), nil
}
