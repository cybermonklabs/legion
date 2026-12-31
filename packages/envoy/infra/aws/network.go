package aws

import (
	"fmt"
	"strconv"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const networkCidr = "10.0.0.0/16"

var (
	privateSubnetCidrs = [2]string{"10.0.0.0/19", "10.0.32.0/19"}
	publicSubnetCidrs  = [2]string{"10.0.128.0/20", "10.0.144.0/20"}
)

type network struct {
	vpcId          pulumi.StringOutput
	cidr           pulumi.StringOutput
	privateSubnets []pulumi.StringInput
	zones          pulumi.StringArrayOutput
	egress         []pulumi.Resource
}

func newNetwork(ctx *pulumi.Context, name string, tags pulumi.StringMap, child []pulumi.ResourceOption,
	invoke pulumi.InvokeOption, zonalEgress bool,
) (*network, error) {
	zones := awssdk.GetAvailabilityZonesOutput(ctx, awssdk.GetAvailabilityZonesOutputArgs{
		State: pulumi.String("available"),
		Filters: awssdk.GetAvailabilityZonesFilterArray{awssdk.GetAvailabilityZonesFilterArgs{
			Name: pulumi.String("opt-in-status"), Values: pulumi.StringArray{pulumi.String("opt-in-not-required")},
		}},
	}, invoke).
		Names().ApplyT(func(names []string) ([]string, error) {
		if len(names) < len(privateSubnetCidrs) {
			return nil, fmt.Errorf("%s-vpc needs %d availability zones, and the aws provider's region lists %d", name, len(privateSubnetCidrs), len(names))
		}
		return names, nil
	}).(pulumi.StringArrayOutput)

	vpc, err := ec2.NewVpc(ctx, name+"-vpc", &ec2.VpcArgs{
		CidrBlock:          pulumi.String(networkCidr),
		EnableDnsSupport:   pulumi.Bool(true),
		EnableDnsHostnames: pulumi.Bool(true),
		Tags:               tags,
	}, child...)
	if err != nil {
		return nil, err
	}
	subnets := func(kind string, cidrs [2]string) ([]pulumi.StringInput, error) {
		ids := make([]pulumi.StringInput, len(cidrs))
		for i, cidr := range cidrs {
			subnet, err := ec2.NewSubnet(ctx, name+"-"+kind+"-"+strconv.Itoa(i), &ec2.SubnetArgs{
				VpcId:            vpc.ID(),
				CidrBlock:        pulumi.String(cidr),
				AvailabilityZone: zones.Index(pulumi.Int(i)),
				Tags:             tags,
			}, child...)
			if err != nil {
				return nil, err
			}
			ids[i] = subnet.ID()
		}
		return ids, nil
	}
	private, err := subnets("private", privateSubnetCidrs)
	if err != nil {
		return nil, err
	}
	public, err := subnets("public", publicSubnetCidrs)
	if err != nil {
		return nil, err
	}

	gateway, err := ec2.NewInternetGateway(ctx, name+"-igw", &ec2.InternetGatewayArgs{VpcId: vpc.ID(), Tags: tags}, child...)
	if err != nil {
		return nil, err
	}
	type routeTable struct {
		name, kind  string
		route       ec2.RouteTableRouteArgs
		subnets     []pulumi.StringInput
		firstSubnet int
	}
	tables := []routeTable{{
		name: name + "-public-routes", kind: "public",
		route: ec2.RouteTableRouteArgs{CidrBlock: pulumi.String("0.0.0.0/0"), GatewayId: gateway.ID()}, subnets: public,
	}}
	egress := []pulumi.Resource{}
	natCount := 1
	if zonalEgress {
		natCount = len(private)
	}
	for i := range natCount {
		suffix := ""
		tableName := name + "-private-routes"
		if i > 0 {
			suffix = "-" + strconv.Itoa(i)
			tableName = name + "-private" + suffix + "-route-table"
		}
		address, err := ec2.NewEip(ctx, name+"-nat-eip"+suffix, &ec2.EipArgs{Domain: pulumi.String("vpc"), Tags: tags}, child...)
		if err != nil {
			return nil, err
		}
		nat, err := ec2.NewNatGateway(ctx, name+"-nat"+suffix, &ec2.NatGatewayArgs{
			AllocationId: address.AllocationId,
			SubnetId:     public[i],
			Tags:         tags,
		}, withOpts(child, pulumi.DependsOn([]pulumi.Resource{gateway}))...)
		if err != nil {
			return nil, err
		}
		egress = append(egress, nat)
		tableSubnets := private
		if zonalEgress {
			tableSubnets = private[i : i+1]
		}
		tables = append(tables, routeTable{
			name: tableName, kind: "private", subnets: tableSubnets, firstSubnet: i,
			route: ec2.RouteTableRouteArgs{CidrBlock: pulumi.String("0.0.0.0/0"), NatGatewayId: nat.ID()},
		})
	}
	for _, table := range tables {
		routes, err := ec2.NewRouteTable(ctx, table.name, &ec2.RouteTableArgs{
			VpcId:  vpc.ID(),
			Routes: ec2.RouteTableRouteArray{table.route},
			Tags:   tags,
		}, child...)
		if err != nil {
			return nil, err
		}
		for i, subnet := range table.subnets {
			association, err := ec2.NewRouteTableAssociation(ctx, name+"-"+table.kind+"-"+strconv.Itoa(table.firstSubnet+i)+"-routes", &ec2.RouteTableAssociationArgs{
				RouteTableId: routes.ID(),
				SubnetId:     subnet,
			}, child...)
			if err != nil {
				return nil, err
			}
			egress = append(egress, association)
		}
		egress = append(egress, routes)
	}
	return &network{vpcId: vpc.ID().ToStringOutput(), cidr: vpc.CidrBlock, privateSubnets: private, zones: zones, egress: egress}, nil
}

type taskNetwork struct {
	vpcId   pulumi.StringOutput
	subnets []pulumi.StringInput
	made    *network
}

func resolveTaskNetwork(ctx *pulumi.Context, name string, vpcId pulumi.StringInput, subnets []pulumi.StringInput,
	tags pulumi.StringMap, child []pulumi.ResourceOption, invoke pulumi.InvokeOption,
) (taskNetwork, error) {
	return resolveNetworkWithEgress(ctx, name, vpcId, subnets, tags, child, invoke, false)
}

func resolveDispatchNetwork(ctx *pulumi.Context, name string, vpcId pulumi.StringInput, subnets []pulumi.StringInput,
	tags pulumi.StringMap, child []pulumi.ResourceOption, invoke pulumi.InvokeOption,
) (taskNetwork, error) {
	return resolveNetworkWithEgress(ctx, name, vpcId, subnets, tags, child, invoke, true)
}

func resolveNetworkWithEgress(ctx *pulumi.Context, name string, vpcId pulumi.StringInput, subnets []pulumi.StringInput,
	tags pulumi.StringMap, child []pulumi.ResourceOption, invoke pulumi.InvokeOption, zonalEgress bool,
) (taskNetwork, error) {
	switch {
	case len(subnets) == 0:
		made, err := newNetwork(ctx, name, tags, child, invoke, zonalEgress)
		if err != nil {
			return taskNetwork{}, err
		}
		return taskNetwork{vpcId: made.vpcId, subnets: made.privateSubnets, made: made}, nil
	case vpcId != nil:
		return taskNetwork{vpcId: vpcId.ToStringOutput(), subnets: subnets}, nil
	}
	return taskNetwork{
		vpcId:   ec2.LookupSubnetOutput(ctx, ec2.LookupSubnetOutputArgs{Id: subnets[0]}, invoke).VpcId(),
		subnets: subnets,
	}, nil
}

func (n taskNetwork) egress() []pulumi.Resource {
	if n.made == nil {
		return nil
	}
	return n.made.egress
}

func (n taskNetwork) exported() (pulumi.StringOutput, pulumi.StringArrayOutput) {
	subnets := pulumi.StringArray(n.subnets).ToStringArrayOutput()
	if n.made == nil {
		return n.vpcId, subnets
	}
	after := func(value any) pulumi.ArrayOutput {
		values := []any{value}
		for _, r := range n.made.egress {
			values = append(values, r.URN())
		}
		return pulumi.All(values...)
	}
	return after(n.vpcId).ApplyT(func(v []any) string { return v[0].(string) }).(pulumi.StringOutput),
		after(subnets).ApplyT(func(v []any) []string { return v[0].([]string) }).(pulumi.StringArrayOutput)
}

func (n taskNetwork) cidrOf(ctx *pulumi.Context, invoke pulumi.InvokeOption) pulumi.StringOutput {
	if n.made != nil {
		return n.made.cidr
	}
	return ec2.LookupVpcOutput(ctx, ec2.LookupVpcOutputArgs{Id: n.vpcId}, invoke).CidrBlock()
}

func (n taskNetwork) ingressVpcCidr(ctx *pulumi.Context, invoke pulumi.InvokeOption, fromVpcCidr bool) pulumi.StringInput {
	if n.made == nil && !fromVpcCidr {
		return nil
	}
	return n.cidrOf(ctx, invoke)
}
