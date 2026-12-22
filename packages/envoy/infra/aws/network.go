package aws

import (
	"fmt"
	"strconv"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// The address plan of a network a component makes: a /16, two private /19s its tasks run in, and
// two public /20s holding the NAT gateway, one subnet of each kind per availability zone.
const networkCidr = "10.0.0.0/16"

var (
	privateSubnetCidrs = [2]string{"10.0.0.0/19", "10.0.32.0/19"}
	publicSubnetCidrs  = [2]string{"10.0.128.0/20", "10.0.144.0/20"}
)

// network is a VPC a component made: its id, its CIDR, the private subnets its tasks run in, the
// zones those subnets are in, in their order, and egress, what a task waits for before it can
// reach the internet: the NAT gateway, and both route tables with their associations, the private
// one to the NAT gateway and the public one that takes the NAT gateway's own traffic to the
// internet gateway.
type network struct {
	vpcId          pulumi.StringOutput
	cidr           pulumi.StringOutput
	privateSubnets []pulumi.StringInput
	zones          pulumi.StringArrayOutput
	egress         []pulumi.Resource
}

// newNetwork registers <name>-vpc, with DNS support and hostnames for a private DNS namespace;
// <name>-private-<i> and <name>-public-<i> in the first two availability zones the aws provider
// lists as available, and only Availability Zones (opt-in-not-required): an opted-in Local or
// Wavelength Zone takes no Fargate task or EFS mount target; the internet gateway <name>-igw; one NAT gateway <name>-nat in public subnet 0
// with its address <name>-nat-eip; and the route tables <name>-public-routes (to the internet
// gateway) and <name>-private-routes (to the NAT gateway), each associated with its subnets as
// <name>-public-<i>-routes and <name>-private-<i>-routes. A task in a private subnet gets no public
// address and reaches the internet through the NAT gateway. invoke carries the component, so the
// zones are read through its aws provider.
func newNetwork(ctx *pulumi.Context, name string, tags pulumi.StringMap, child []pulumi.ResourceOption,
	invoke pulumi.InvokeOption,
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
	address, err := ec2.NewEip(ctx, name+"-nat-eip", &ec2.EipArgs{Domain: pulumi.String("vpc"), Tags: tags}, child...)
	if err != nil {
		return nil, err
	}
	// A public NAT gateway sends its traffic through the internet gateway, so it waits for it.
	nat, err := ec2.NewNatGateway(ctx, name+"-nat", &ec2.NatGatewayArgs{
		AllocationId: address.AllocationId,
		SubnetId:     public[0],
		Tags:         tags,
	}, append(append([]pulumi.ResourceOption{}, child...), pulumi.DependsOn([]pulumi.Resource{gateway}))...)
	if err != nil {
		return nil, err
	}

	egress := []pulumi.Resource{nat}
	for _, table := range []struct {
		kind    string
		route   ec2.RouteTableRouteArgs
		subnets []pulumi.StringInput
	}{
		{"public", ec2.RouteTableRouteArgs{CidrBlock: pulumi.String("0.0.0.0/0"), GatewayId: gateway.ID()}, public},
		{"private", ec2.RouteTableRouteArgs{CidrBlock: pulumi.String("0.0.0.0/0"), NatGatewayId: nat.ID()}, private},
	} {
		routes, err := ec2.NewRouteTable(ctx, name+"-"+table.kind+"-routes", &ec2.RouteTableArgs{
			VpcId:  vpc.ID(),
			Routes: ec2.RouteTableRouteArray{table.route},
			Tags:   tags,
		}, child...)
		if err != nil {
			return nil, err
		}
		for i, subnet := range table.subnets {
			association, err := ec2.NewRouteTableAssociation(ctx, name+"-"+table.kind+"-"+strconv.Itoa(i)+"-routes", &ec2.RouteTableAssociationArgs{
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

// taskNetwork is where a component's task runs: its VPC and its subnets, named by the consumer or
// made by the component, and, when the component made it, the VPC's CIDR.
type taskNetwork struct {
	vpcId   pulumi.StringOutput
	subnets []pulumi.StringInput
	made    *network
}

// resolveTaskNetwork returns the network the consumer names, or makes one (newNetwork) when it
// names no subnet. With subnets and no vpcId, the VPC is the first subnet's, read through the
// component's aws provider; a subnet unknown under preview leaves it unknown. The resolver has
// refused every other combination.
func resolveTaskNetwork(ctx *pulumi.Context, name string, vpcId pulumi.StringInput, subnets []pulumi.StringInput,
	tags pulumi.StringMap, child []pulumi.ResourceOption, invoke pulumi.InvokeOption,
) (taskNetwork, error) {
	switch {
	case len(subnets) == 0:
		made, err := newNetwork(ctx, name, tags, child, invoke)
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

// egress is what a service on a network the component made waits for, so its tasks start with a
// route to the internet (the image pull and the secrets' injection need one): the NAT gateway and
// both route tables with their associations. A network the consumer names adds no dependency.
func (n taskNetwork) egress() []pulumi.Resource {
	if n.made == nil {
		return nil
	}
	return n.made.egress
}

// exported is the network's VPC and subnets as the component outputs them. On a network the
// component made, both resolve only after its egress, so a second component given them waits for
// the NAT gateway and the routes as the first one's service does, whether or not it orders itself
// after that service. A network the consumer names they return as given. Each output joins its own
// value with the egress resources' URNs alone, so an unknown subnet in a preview leaves the VPC
// known. pulumi.OutputWithDependencies would attach the egress without the join, but in the pinned
// SDK it reads its input's dependencies unlocked while that output is still resolving, which the
// race detector reports (internal.OutputWithDependencies reads state.deps; fulfillValue writes it).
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

// cidrOf is the CIDR of the network's VPC: the one the component gave the VPC it made, or the named
// VPC's, read through the component's aws provider only when a group the component makes needs it.
func (n taskNetwork) cidrOf(ctx *pulumi.Context, invoke pulumi.InvokeOption) pulumi.StringOutput {
	if n.made != nil {
		return n.made.cidr
	}
	return ec2.LookupVpcOutput(ctx, ec2.LookupVpcOutputArgs{Id: n.vpcId}, invoke).CidrBlock()
}

// ingressVpcCidr is the VPC CIDR a made task group admits: a made network always admits its VPC, a
// given one only when fromVpcCidr asks. Nil admits no VPC-wide source.
func (n taskNetwork) ingressVpcCidr(ctx *pulumi.Context, invoke pulumi.InvokeOption, fromVpcCidr bool) pulumi.StringInput {
	if n.made == nil && !fromVpcCidr {
		return nil
	}
	return n.cidrOf(ctx, invoke)
}
