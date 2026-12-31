package aws_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/stretchr/testify/require"
)

func TestDispatchUsesAnEgressGatewayInEachPrivateSubnetZone(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	require.Equal(t, "10.0.0.0/16", children["dispatch-vpc"].Inputs["cidrBlock"].StringValue())

	for _, zone := range []struct {
		private, public, cidr, association, table, gateway string
	}{
		{"dispatch-private-0", "dispatch-public-0", "10.0.0.0/19", "dispatch-private-0-routes", "dispatch-private-routes", "dispatch-nat"},
		{"dispatch-private-1", "dispatch-public-1", "10.0.32.0/19", "dispatch-private-1-routes", "dispatch-private-1-route-table", "dispatch-nat-1"},
	} {
		private, public := children[zone.private], children[zone.public]
		require.Equal(t, "dispatch-vpc_id", private.Inputs["vpcId"].StringValue())
		require.Equal(t, "dispatch-vpc_id", public.Inputs["vpcId"].StringValue())
		require.Equal(t, zone.cidr, private.Inputs["cidrBlock"].StringValue())
		az := private.Inputs["availabilityZone"].StringValue()
		require.NotEmpty(t, az, zone.private)
		require.Equal(t, az, public.Inputs["availabilityZone"].StringValue(), zone.public)

		association := children[zone.association].Inputs
		require.Equal(t, zone.private+"_id", association["subnetId"].StringValue())
		require.Equal(t, zone.table+"_id", association["routeTableId"].StringValue(), zone.private)
		routes := children[zone.table].Inputs["routes"].ArrayValue()
		require.Len(t, routes, 1, zone.table)
		route := routes[0].ObjectValue()
		require.Equal(t, "0.0.0.0/0", route["cidrBlock"].StringValue())
		require.Equal(t, zone.gateway+"_id", route["natGatewayId"].StringValue())
		require.Equal(t, zone.public+"_id", children[zone.gateway].Inputs["subnetId"].StringValue())
	}
	require.NotEqual(t, children["dispatch-private-0"].Inputs["availabilityZone"], children["dispatch-private-1"].Inputs["availabilityZone"])
	require.NotEqual(t, children["dispatch-nat"].Inputs["allocationId"], children["dispatch-nat-1"].Inputs["allocationId"])
}

func TestDispatchLeavesSuppliedSubnetRoutesWithTheirOwner(t *testing.T) {
	children, err := runDefaultDispatch(t, listenerDispatchArgs())
	require.NoError(t, err)
	require.Equal(t, "vpc-example", children["dispatch-task-sg"].Inputs["vpcId"].StringValue())
	placement := children["dispatch-service"].Inputs["networkConfiguration"].ObjectValue()
	require.Equal(t, []resource.PropertyValue{resource.NewProperty("subnet-a"), resource.NewProperty("subnet-b")}, placement["subnets"].ArrayValue())
	for _, child := range children {
		require.NotContains(t, []string{
			"aws:ec2/vpc:Vpc", "aws:ec2/subnet:Subnet", "aws:ec2/internetGateway:InternetGateway", "aws:ec2/eip:Eip",
			"aws:ec2/natGateway:NatGateway", "aws:ec2/routeTable:RouteTable", "aws:ec2/routeTableAssociation:RouteTableAssociation", "aws:ec2/route:Route",
		}, child.Type, "%s would change the supplied network", child.Name)
	}
}
