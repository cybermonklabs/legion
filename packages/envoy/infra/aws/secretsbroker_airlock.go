package aws

import (
	"fmt"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lb"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/route53"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

func (b *brokerBuild) newAirlock() (ecs.ServiceLoadBalancerArgs, pulumi.Resource, error) {
	s, a := b.s, b.args.Airlock
	var attachment ecs.ServiceLoadBalancerArgs
	security, err := ec2.NewSecurityGroup(b.ctx, s.logical("airlock-sg"), &ec2.SecurityGroupArgs{
		Description: pulumi.String("TLS ingress to the broker Airlock proxy"), VpcId: b.vpcId, Tags: b.tags(""),
	}, b.child...)
	if err != nil {
		return attachment, nil, err
	}
	b.airlockGroup = security.ID().ToStringOutput()
	for i, caller := range a.ClientSecurityGroupIds {
		if err := b.groupRule(s.logical(fmt.Sprintf("airlock-ingress-%d", i)), "ingress", b.airlockGroup, caller, brokerProxyPort); err != nil {
			return attachment, nil, err
		}
	}
	if err := b.groupRule(s.logical("airlock-egress-proxy"), "egress", b.airlockGroup, b.taskGroup, brokerProxyPort); err != nil {
		return attachment, nil, err
	}
	if err := b.groupRule(s.logical("task-ingress-airlock-proxy"), "ingress", b.taskGroup, b.airlockGroup, brokerProxyPort); err != nil {
		return attachment, nil, err
	}
	balancer, err := lb.NewLoadBalancer(b.ctx, s.logical("airlock-nlb"), &lb.LoadBalancerArgs{
		Name: pulumi.String(s.physical("nlb")), LoadBalancerType: pulumi.String("network"), Internal: pulumi.Bool(true),
		SecurityGroups: pulumi.StringArray{security.ID()}, Subnets: b.subnetIds,
		EnableCrossZoneLoadBalancing: pulumi.Bool(true), Tags: b.tags(""),
	}, b.child...)
	if err != nil {
		return attachment, nil, err
	}
	targets, err := lb.NewTargetGroup(b.ctx, s.logical("airlock-target-group"), &lb.TargetGroupArgs{
		Name: pulumi.String(s.physical("atg")), TargetType: pulumi.String("ip"), Port: pulumi.Int(brokerProxyPort),
		Protocol: pulumi.String("TCP"), VpcId: b.vpcId,
		DeregistrationDelay: pulumi.Int(brokerDeregistrationDelaySeconds), ConnectionTermination: pulumi.Bool(true),
		HealthCheck: lb.TargetGroupHealthCheckArgs{
			Enabled: pulumi.Bool(true), Protocol: pulumi.String("TCP"), Port: pulumi.String("traffic-port"),
		},
		Tags: b.tags(""),
	}, b.child...)
	if err != nil {
		return attachment, nil, err
	}
	listener, err := lb.NewListener(b.ctx, s.logical("airlock-listener"), &lb.ListenerArgs{
		LoadBalancerArn: balancer.Arn, Port: pulumi.Int(brokerProxyPort), Protocol: pulumi.String("TLS"),
		CertificateArn: a.CertificateArn, SslPolicy: pulumi.String("ELBSecurityPolicy-TLS13-1-2-2021-06"),
		DefaultActions: lb.ListenerDefaultActionArray{lb.ListenerDefaultActionArgs{Type: pulumi.String("forward"), TargetGroupArn: targets.Arn}},
		Tags:           b.tags(""),
	}, b.child...)
	if err != nil {
		return attachment, nil, err
	}
	record, err := route53.NewRecord(b.ctx, s.logical("airlock-dns"), &route53.RecordArgs{
		Name: pulumi.String(a.Hostname), ZoneId: a.PrivateZoneId, Type: pulumi.String("A"),
		Aliases: route53.RecordAliasArray{route53.RecordAliasArgs{
			Name: balancer.DnsName, ZoneId: balancer.ZoneId, EvaluateTargetHealth: pulumi.Bool(true),
		}},
	}, b.child...)
	if err != nil {
		return attachment, nil, err
	}
	b.airlockURL = pulumi.Sprintf("https://%s:%d", record.Fqdn.ApplyT(func(name string) string {
		return a.Hostname
	}).(pulumi.StringOutput), brokerProxyPort)
	return ecs.ServiceLoadBalancerArgs{
		TargetGroupArn: targets.Arn, ContainerName: pulumi.String(s.logical("broker")), ContainerPort: pulumi.Int(brokerProxyPort),
	}, listener, nil
}
