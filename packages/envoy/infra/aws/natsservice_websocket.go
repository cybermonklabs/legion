package aws

import (
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lb"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/aws/rendering"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

// NatsWebsocketArgs configures an internal TLS entry point for broker-authenticated WebSocket clients.
type NatsWebsocketArgs struct {
	Hostname          string             `pulumi:"hostname"`
	CertificateArn    pulumi.StringInput `pulumi:"certificateArn"`
	IngressCidrBlocks []string           `pulumi:"ingressCidrBlocks"`
}

func (a *NatsWebsocketArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "NatsWebsocket") }

func (a *NatsWebsocketArgs) validate(args *NatsServiceArgs) error {
	if a == nil {
		return nil
	}
	if args.Authorization == nil || args.Authorization.Callout == nil {
		return core.InputErrorf("websocket", "websocket requires the NATS authentication callout; static users remain limited to NATS TCP")
	}
	if len(a.Hostname) > 253 || !strings.Contains(a.Hostname, ".") {
		return core.InputErrorf("websocket.hostname", "websocket.hostname must be a DNS name without a port, scheme or path")
	}
	for _, label := range strings.Split(a.Hostname, ".") {
		if !natsDNSLabel.MatchString(label) {
			return core.InputErrorf("websocket.hostname", "websocket.hostname must be a lowercase DNS name without a port, scheme or path")
		}
	}
	if _, err := netip.ParseAddr(a.Hostname); err == nil {
		return core.InputErrorf("websocket.hostname", "websocket.hostname must be named in the TLS certificate and must not be an IP address")
	}
	if a.CertificateArn == nil {
		return core.InputErrorf("websocket.certificateArn", "websocket.certificateArn is required")
	}
	if value, ok := a.CertificateArn.(pulumi.String); ok && !validWebsocketCertificate(string(value), args.Region) {
		return core.InputErrorf("websocket.certificateArn", "websocket.certificateArn must be an ACM certificate ARN in the NATS region")
	}
	if len(a.IngressCidrBlocks) == 0 {
		return core.InputErrorf("websocket.ingressCidrBlocks", "name at least one client IPv4 CIDR for the internal WebSocket entry point")
	}
	seen := make(map[netip.Prefix]bool, len(a.IngressCidrBlocks))
	for i, block := range a.IngressCidrBlocks {
		cidr, err := netip.ParsePrefix(block)
		if err != nil || !cidr.Addr().Is4() || cidr.Masked() != cidr || seen[cidr] {
			return core.InputErrorf("websocket.ingressCidrBlocks", "websocket.ingressCidrBlocks[%d] must be a distinct IPv4 network CIDR", i)
		}
		seen[cidr] = true
	}
	return nil
}

var acmCertificateResource = regexp.MustCompile(`^certificate/[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func validWebsocketCertificate(value, region string) bool {
	id, err := arn.Parse(value)
	return err == nil && id.Service == "acm" && id.AccountID != "" && id.Region != "" &&
		(region == "" || id.Region == region) && acmCertificateResource.MatchString(id.Resource)
}

type natsWebsocket struct {
	originGroup, dnsName pulumi.StringOutput
	targetGroups         []pulumi.StringInput
	waits                []pulumi.Resource
}

func natsWebsocketPhysicalName(ctx *pulumi.Context, logicalName string) string {
	sum := sha256.Sum256([]byte(ctx.Project() + "/" + ctx.Stack() + "/" + logicalName))
	return "nats-ws-" + hex.EncodeToString(sum[:10])
}

func newNatsWebsocket(ctx *pulumi.Context, name string, args *NatsWebsocketArgs, members []natsMember, network taskNetwork,
	region pulumi.StringOutput, tags pulumi.StringMap, opts ...pulumi.ResourceOption,
) (*natsWebsocket, error) {
	if args == nil {
		return nil, nil
	}
	name += "-websocket"
	front, err := ec2.NewSecurityGroup(ctx, name+"-frontend-sg", &ec2.SecurityGroupArgs{
		VpcId: network.vpcId, Description: pulumi.String("Internal NATS TLS WebSocket clients"), Tags: tags,
	}, opts...)
	if err != nil {
		return nil, err
	}
	origin, err := ec2.NewSecurityGroup(ctx, name+"-origin-sg", &ec2.SecurityGroupArgs{
		VpcId: network.vpcId, Description: pulumi.String("NATS WebSocket ingress from the TLS load balancer"), Tags: tags,
	}, opts...)
	if err != nil {
		return nil, err
	}
	clients, err := ec2.NewSecurityGroupRule(ctx, name+"-frontend-ingress", &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String("ingress"), SecurityGroupId: front.ID(), Protocol: pulumi.String("tcp"),
		FromPort: pulumi.Int(443), ToPort: pulumi.Int(443), CidrBlocks: pulumi.ToStringArray(args.IngressCidrBlocks),
	}, opts...)
	if err != nil {
		return nil, err
	}
	toOrigin, err := natsGroupRule(ctx, name+"-frontend-egress", "egress", rendering.NatsWebsocketPort, front.ID(), origin.ID(), opts...)
	if err != nil {
		return nil, err
	}
	fromFront, err := natsGroupRule(ctx, name+"-origin-ingress", "ingress", rendering.NatsWebsocketPort, origin.ID(), front.ID(), opts...)
	if err != nil {
		return nil, err
	}
	balancer, err := lb.NewLoadBalancer(ctx, name, &lb.LoadBalancerArgs{
		Name:     pulumi.String(natsWebsocketPhysicalName(ctx, name)),
		Internal: pulumi.Bool(true), LoadBalancerType: pulumi.String("network"),
		Subnets: pulumi.StringArray(network.subnets), SecurityGroups: pulumi.StringArray{front.ID()},
		EnableCrossZoneLoadBalancing: pulumi.Bool(true), Tags: tags,
	}, opts...)
	if err != nil {
		return nil, err
	}
	result := &natsWebsocket{originGroup: origin.ID().ToStringOutput(), dnsName: balancer.DnsName}
	for _, member := range members {
		targetName := name + member.suffix + "-targets"
		target, err := lb.NewTargetGroup(ctx, targetName, &lb.TargetGroupArgs{
			Name:  pulumi.String(natsWebsocketPhysicalName(ctx, targetName)),
			VpcId: network.vpcId, TargetType: pulumi.String("ip"), Protocol: pulumi.String("TCP"),
			Port: pulumi.Int(rendering.NatsWebsocketPort), PreserveClientIp: pulumi.String("false"),
			DeregistrationDelay: pulumi.Int(30), ConnectionTermination: pulumi.Bool(true), Tags: tags,
			HealthCheck: lb.TargetGroupHealthCheckArgs{Protocol: pulumi.String("TCP"), Port: pulumi.String("traffic-port")},
		}, opts...)
		if err != nil {
			return nil, err
		}
		result.targetGroups = append(result.targetGroups, target.Arn)
	}
	certificate := pulumi.All(args.CertificateArn, region).ApplyT(func(v []any) (string, error) {
		value := v[0].(string)
		if !validWebsocketCertificate(value, v[1].(string)) {
			return "", core.InputErrorf("websocket.certificateArn", "websocket.certificateArn must be an ACM certificate ARN in the NATS region")
		}
		return value, nil
	}).(pulumi.StringOutput)
	forward := lb.ListenerDefaultActionArgs{Type: pulumi.String("forward")}
	if len(result.targetGroups) == 1 {
		forward.TargetGroupArn = result.targetGroups[0]
	} else {
		groups := make(lb.ListenerDefaultActionForwardTargetGroupArray, len(result.targetGroups))
		for i, arn := range result.targetGroups {
			groups[i] = lb.ListenerDefaultActionForwardTargetGroupArgs{Arn: arn, Weight: pulumi.Int(1)}
		}
		forward.Forward = lb.ListenerDefaultActionForwardArgs{TargetGroups: groups}
	}
	listener, err := lb.NewListener(ctx, name+"-tls", &lb.ListenerArgs{
		LoadBalancerArn: balancer.Arn, Protocol: pulumi.String("TLS"), Port: pulumi.Int(443), CertificateArn: certificate,
		SslPolicy: pulumi.String("ELBSecurityPolicy-TLS13-1-2-2021-06"), AlpnPolicy: pulumi.String("HTTP1Only"),
		DefaultActions: lb.ListenerDefaultActionArray{forward}, Tags: tags,
	}, opts...)
	if err != nil {
		return nil, err
	}
	result.waits = []pulumi.Resource{clients, toOrigin, fromFront, listener}
	return result, nil
}
