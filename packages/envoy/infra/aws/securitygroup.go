package aws

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

var cidrRuleName = strings.NewReplacer(".", "-", "/", "-")

// TaskClientArgs names a client group with a stable key for its ingress rule.
type TaskClientArgs struct {
	Key             string             `pulumi:"key"`
	SecurityGroupId pulumi.StringInput `pulumi:"securityGroupId"`
}

func (a *TaskClientArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "TaskClient") }

func validateTaskIngress(subnets int, group pulumi.StringInput, clients []TaskClientArgs, blocks []string, vpc bool) error {
	if group != nil {
		for _, input := range []struct {
			name string
			set  bool
		}{{"clients", len(clients) > 0}, {"ingressCidrBlocks", len(blocks) > 0}, {"ingressFromVpcCidr", vpc}} {
			if input.set {
				return core.InputErrorf(input.name, "%s is given beside securityGroupId: configure the named group yourself", input.name)
			}
		}
	}
	seen := make(map[string]bool, len(clients))
	literalGroups := make(map[string]string, len(clients))
	for i, client := range clients {
		if !peerKeyRe.MatchString(client.Key) || seen[client.Key] {
			return core.InputErrorf(fmt.Sprintf("clients[%d].key", i), "clients[%d].key must be a distinct lowercase key", i)
		}
		seen[client.Key] = true
		if client.SecurityGroupId == nil {
			return core.InputErrorf(fmt.Sprintf("clients[%d].securityGroupId", i), "clients[%d] names no security group", i)
		}
		if literal, ok := client.SecurityGroupId.(pulumi.String); ok {
			if prior, exists := literalGroups[string(literal)]; exists {
				return core.InputErrorf("clients", "client %q duplicates client %q", client.Key, prior)
			}
			literalGroups[string(literal)] = client.Key
		}
	}
	cidrs := make(map[string]bool, len(blocks))
	for i, block := range blocks {
		_, parsed, err := net.ParseCIDR(block)
		if err != nil {
			return core.InputErrorf("ingressCidrBlocks", "ingressCidrBlocks[%d] must be an IPv4 CIDR block", i)
		}
		if _, bits := parsed.Mask.Size(); bits != 32 {
			return core.InputErrorf("ingressCidrBlocks", "ingressCidrBlocks[%d] must be an IPv4 CIDR block", i)
		}
		if block != parsed.String() {
			return core.InputErrorf("ingressCidrBlocks", "ingressCidrBlocks[%d] %s is not a network address: write %s", i, block, parsed.String())
		}
		if cidrs[block] {
			return core.InputErrorf("ingressCidrBlocks", "ingressCidrBlocks[%d] repeats %s", i, block)
		}
		cidrs[block] = true
		if subnets == 0 && group == nil && block == networkCidr {
			return core.InputErrorf("ingressCidrBlocks", "ingressCidrBlocks[%d] %s duplicates the VPC CIDR %s", i, block, networkCidr)
		}
	}
	if subnets > 0 && group == nil && len(clients) == 0 && len(blocks) == 0 && !vpc {
		return core.InputErrorf("clients", "name clients or ingressCidrBlocks, or set ingressFromVpcCidr: true to keep the VPC CIDR rule")
	}
	return nil
}

// taskIngress is what newTaskSecurityGroup admits on each of ports: vpcCidr unless nil, each CIDR
// block and each client's group.
type taskIngress struct {
	ports      []int
	vpcCidr    pulumi.StringInput
	cidrBlocks []string
	clients    []TaskClientArgs
}

// newTaskSecurityGroup registers separate ingress rules and an egress rule. The provider removes
// the group's default egress, so tasks wait for the rules before starting.
func newTaskSecurityGroup(ctx *pulumi.Context, name, description string, vpcId pulumi.StringInput, ingress taskIngress,
	tags pulumi.StringMap, child []pulumi.ResourceOption,
) (pulumi.StringOutput, []pulumi.Resource, error) {
	group, err := ec2.NewSecurityGroup(ctx, name+"-sg", &ec2.SecurityGroupArgs{
		VpcId: vpcId, Description: pulumi.String(description), Tags: tags,
	}, child...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	rules := make([]pulumi.Resource, 0, len(ingress.ports)*(len(ingress.clients)+len(ingress.cidrBlocks)+1)+1)
	for _, port := range ingress.ports {
		add := func(suffix string, cidrs pulumi.StringArray, source pulumi.StringInput) error {
			rule, err := ec2.NewSecurityGroupRule(ctx, name+"-sg-ingress-"+suffix, &ec2.SecurityGroupRuleArgs{
				Type: pulumi.String("ingress"), SecurityGroupId: group.ID(), Protocol: pulumi.String("tcp"),
				FromPort: pulumi.Int(port), ToPort: pulumi.Int(port), CidrBlocks: cidrs,
				SourceSecurityGroupId: source,
			}, child...)
			if err == nil {
				rules = append(rules, rule)
			}
			return err
		}
		if ingress.vpcCidr != nil {
			if err := add(strconv.Itoa(port), pulumi.StringArray{ingress.vpcCidr}, nil); err != nil {
				return pulumi.StringOutput{}, nil, err
			}
		}
		for _, block := range ingress.cidrBlocks {
			suffix := "cidr-" + cidrRuleName.Replace(block)
			if err := add(suffix, pulumi.StringArray{pulumi.String(block)}, nil); err != nil {
				return pulumi.StringOutput{}, nil, err
			}
		}
		for _, client := range ingress.clients {
			if err := add("client-"+client.Key, nil, client.SecurityGroupId); err != nil {
				return pulumi.StringOutput{}, nil, err
			}
		}
	}
	egress, err := ec2.NewSecurityGroupRule(ctx, name+"-sg-egress", &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String("egress"), SecurityGroupId: group.ID(), Protocol: pulumi.String("-1"),
		FromPort: pulumi.Int(0), ToPort: pulumi.Int(0), CidrBlocks: pulumi.StringArray{pulumi.String("0.0.0.0/0")},
	}, child...)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	return group.ID().ToStringOutput(), append(rules, egress), nil
}
