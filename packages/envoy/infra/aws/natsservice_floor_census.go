package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

type NatsFloorCensusArgs struct {
	Image   string           `pulumi:"image"`
	Hub     string           `pulumi:"hub"`
	Clients []TaskClientArgs `pulumi:"clients,optional"`
}

func (c *NatsFloorCensusArgs) Annotate(a infer.Annotator) {
	a.SetToken("aws", "NatsFloorCensus")
	a.Describe(&c.Image, "The Envoy image, pinned by digest, whose envoy-floor-census runs beside NATS in the task.")
	a.Describe(&c.Hub, "The hub label of the census's series: the host and port of the first server in Dispatch's NATS_URLS, as that setting writes them.")
	a.Describe(&c.Clients, "The security groups admitted to the census's series, port 9090, on a task group that the component makes.")
}

func (c *NatsFloorCensusArgs) core() *core.FloorCensus {
	if c == nil {
		return nil
	}
	return &core.FloorCensus{Image: c.Image, Hub: c.Hub}
}

func (c *NatsFloorCensusArgs) check(groupNamed bool) error {
	if c == nil {
		return nil
	}
	if !imageByDigest.MatchString(c.Image) {
		return core.InputErrorf("floorCensus.image", "floorCensus.image %q is not an image by digest, <repository>@sha256:<64 hex>", c.Image)
	}
	if err := c.core().Check(); err != nil {
		return err
	}
	switch {
	case groupNamed && len(c.Clients) > 0:
		return core.InputErrorf("floorCensus.clients", "floorCensus.clients is given beside securityGroupId: configure the named group yourself")
	case !groupNamed && len(c.Clients) == 0:
		return core.InputErrorf("floorCensus.clients", "floorCensus.clients names no security group, so nothing would read the census's series")
	}
	return checkTaskClients("floorCensus.clients", c.Clients)
}

func (c *NatsFloorCensusArgs) admitClients(ctx *pulumi.Context, name string, group pulumi.StringInput, child []pulumi.ResourceOption) ([]pulumi.Resource, error) {
	if c == nil {
		return nil, nil
	}
	rules := make([]pulumi.Resource, len(c.Clients))
	for i, client := range c.Clients {
		rule, err := ec2.NewSecurityGroupRule(ctx, name+"-sg-ingress-floor-census-"+client.Key, &ec2.SecurityGroupRuleArgs{
			Type: pulumi.String("ingress"), SecurityGroupId: group, Protocol: pulumi.String("tcp"),
			FromPort: pulumi.Int(core.FloorCensusSeriesPort), ToPort: pulumi.Int(core.FloorCensusSeriesPort),
			SourceSecurityGroupId: client.SecurityGroupId,
		}, child...)
		if err != nil {
			return nil, err
		}
		rules[i] = rule
	}
	return rules, nil
}
