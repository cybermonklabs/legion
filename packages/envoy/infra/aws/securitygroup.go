package aws

import (
	"strconv"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// taskIngressCIDRs retains the private VPC rule only for a network made by this component.
func taskIngressCIDRs(network taskNetwork, blocks []string) pulumi.StringArray {
	cidrs := make(pulumi.StringArray, 0, len(blocks)+1)
	if network.made != nil {
		cidrs = append(cidrs, network.made.cidr)
	}
	for _, block := range blocks {
		cidrs = append(cidrs, pulumi.String(block))
	}
	return cidrs
}

// newTaskSecurityGroup registers a task group with ingress from the given CIDRs and groups,
// plus egress for image pulls and service traffic. Each rule is a separate resource.
func newTaskSecurityGroup(ctx *pulumi.Context, name, description string, vpcId pulumi.StringInput, ports []int,
	cidrs pulumi.StringArray, groups []pulumi.StringInput, tags pulumi.StringMap, child []pulumi.ResourceOption,
) (pulumi.StringOutput, []pulumi.Resource, error) {
	group, err := ec2.NewSecurityGroup(ctx, name+"-sg", &ec2.SecurityGroupArgs{
		VpcId:       vpcId,
		Description: pulumi.String(description),
		Tags:        tags,
	}, child...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	rules := make([]pulumi.Resource, 0, len(ports)*(len(groups)+1)+1)
	for _, port := range ports {
		prefix := name + "-sg-ingress-" + strconv.Itoa(port)
		if len(cidrs) > 0 {
			ingress, err := ec2.NewSecurityGroupRule(ctx, prefix, &ec2.SecurityGroupRuleArgs{
				Type: pulumi.String("ingress"), SecurityGroupId: group.ID(), Protocol: pulumi.String("tcp"),
				FromPort: pulumi.Int(port), ToPort: pulumi.Int(port), CidrBlocks: cidrs,
			}, child...)
			if err != nil {
				return pulumi.StringOutput{}, nil, err
			}
			rules = append(rules, ingress)
		}
		for i, source := range groups {
			ingress, err := ec2.NewSecurityGroupRule(ctx, prefix+"-client-"+strconv.Itoa(i), &ec2.SecurityGroupRuleArgs{
				Type: pulumi.String("ingress"), SecurityGroupId: group.ID(), Protocol: pulumi.String("tcp"),
				FromPort: pulumi.Int(port), ToPort: pulumi.Int(port), SourceSecurityGroupId: source,
			}, child...)
			if err != nil {
				return pulumi.StringOutput{}, nil, err
			}
			rules = append(rules, ingress)
		}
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
