package aws

import (
	"strconv"

	"github.com/distribution/reference"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lb"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/route53"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

const intakeReceiverContainer = "intake-receiver"

type intakeRoute struct {
	alb     *lb.LoadBalancer
	targets *lb.TargetGroup
	taskSG  pulumi.StringInput
	waits   []pulumi.Resource
}

func newIntakeReceiver(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, image reference.Named, roles roleSettings,
	receiver *iam.Role, queuePolicy *iam.RolePolicy, ciURL, otherURL pulumi.StringInput,
	tags pulumi.StringMap, child []pulumi.ResourceOption, invoke pulumi.InvokeOption,
) (*ecs.Service, intakeRoute, error) {
	route, err := newIntakeRoute(ctx, name, args, tags, child)
	if err != nil {
		return nil, intakeRoute{}, err
	}
	logs, err := newLogGroup(ctx, name+"-receiver-logs", "/ecs/"+name+"-receiver", defaultLogRetentionDays, tags, child)
	if err != nil {
		return nil, intakeRoute{}, err
	}
	execution, err := newIntakeRole(ctx, name+"-execution-role", roles, tags, child)
	if err != nil {
		return nil, intakeRoute{}, err
	}
	secrets := pulumi.All(args.GitHubWebhookSecretArn, args.SlackSigningSecretArn).ApplyT(func(v []any) ([]string, error) {
		return intakeSigningSecrets(v[0].(string), v[1].(string))
	}).(pulumi.StringArrayOutput)
	repository := intakeImageRepository(ctx, image, invoke)
	executionPolicy := pulumi.All(logs.Arn, secrets, repository, args.GitHubWebhookSecretKeyArn, args.SlackSigningSecretKeyArn).
		ApplyT(func(v []any) (string, error) {
			var githubKey, slackKey *string
			if v[3] != nil {
				githubKey = v[3].(*string)
			}
			if v[4] != nil {
				slackKey = v[4].(*string)
			}
			return intakeExecutionDocument(v[0].(string), v[1].([]string), v[2].(string), githubKey, slackKey)
		}).(pulumi.StringOutput)
	policy, err := newInlinePolicy(ctx, name+"-execution", execution.Name, executionPolicy, child)
	if err != nil {
		return nil, intakeRoute{}, err
	}

	region := resolveRegion(ctx, "", invoke)
	definitions := pulumi.All(ciURL, otherURL, logs.Name, region, secrets).ApplyT(func(v []any) string {
		signing := v[4].([]string)
		return core.PyJSON([]core.Object{{
			{Key: "name", Value: intakeReceiverContainer},
			{Key: "image", Value: image.String()},
			{Key: "essential", Value: true},
			{Key: "readonlyRootFilesystem", Value: true},
			{Key: "stopTimeout", Value: 30},
			{Key: "portMappings", Value: []core.Object{{{Key: "containerPort", Value: core.IntakeReceiverPort}}}},
			{Key: "environment", Value: []core.Object{
				environment(core.IntakeQueueCI, v[0].(string)), environment(core.IntakeQueueOther, v[1].(string)),
				environment("ENVOY_INTAKE_LISTEN", ":"+strconv.Itoa(core.IntakeReceiverPort)),
			}},
			{Key: "secrets", Value: []core.Object{
				secretFrom(core.IntakeGitHubSecret, signing[0]),
				secretFrom(core.IntakeSlackSecret, signing[1]),
			}},
			{Key: "logConfiguration", Value: awslogs(v[2].(string), v[3].(string), intakeReceiverContainer)},
		}}, core.PyJSONOptions{EnsureASCII: true})
	}).(pulumi.StringOutput)
	task, err := ecs.NewTaskDefinition(ctx, name+"-receiver-task", fargateTask{
		family: name + "-receiver", cpu: "512", memory: "1024",
		executionRoleArn: execution.Arn, taskRoleArn: receiver.Arn, containerDefinitions: definitions, tags: tags,
	}.args(), withOpts(child, pulumi.DependsOn([]pulumi.Resource{queuePolicy, policy}))...)
	if err != nil {
		return nil, intakeRoute{}, err
	}

	service, err := ecs.NewService(ctx, name+"-receiver", &ecs.ServiceArgs{
		Cluster: args.ClusterArn, TaskDefinition: task.Arn, LaunchType: pulumi.String("FARGATE"),
		DesiredCount: pulumi.Int(4), WaitForSteadyState: pulumi.Bool(true),
		DeploymentMinimumHealthyPercent: pulumi.Int(100), DeploymentMaximumPercent: pulumi.Int(200),
		HealthCheckGracePeriodSeconds: pulumi.Int(60),
		DeploymentCircuitBreaker:      ecs.ServiceDeploymentCircuitBreakerArgs{Enable: pulumi.Bool(true), Rollback: pulumi.Bool(true)},
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: args.SubnetIds, SecurityGroups: pulumi.StringArray{route.taskSG}, AssignPublicIp: pulumi.Bool(false),
		},
		LoadBalancers: ecs.ServiceLoadBalancerArray{ecs.ServiceLoadBalancerArgs{
			TargetGroupArn: route.targets.Arn, ContainerName: pulumi.String(intakeReceiverContainer), ContainerPort: pulumi.Int(core.IntakeReceiverPort),
		}},
		Tags: tags,
	}, withOpts(child, pulumi.DependsOn(route.waits), pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "15m", Update: "15m"}))...)
	if err != nil {
		return nil, intakeRoute{}, err
	}
	if args.HostedZoneId != nil {
		if _, err := route53.NewRecord(ctx, name+"-dns", &route53.RecordArgs{
			ZoneId: args.HostedZoneId, Name: pulumi.String(args.Hostname), Type: pulumi.String("A"),
			Aliases: route53.RecordAliasArray{route53.RecordAliasArgs{
				Name: route.alb.DnsName, ZoneId: route.alb.ZoneId, EvaluateTargetHealth: pulumi.Bool(true),
			}},
		}, withOpts(child, pulumi.DependsOn([]pulumi.Resource{service}))...); err != nil {
			return nil, intakeRoute{}, err
		}
	}
	return service, route, nil
}

func newIntakeRoute(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, tags pulumi.StringMap, child []pulumi.ResourceOption,
) (intakeRoute, error) {
	albGroup, err := ec2.NewSecurityGroup(ctx, name+"-alb-sg", &ec2.SecurityGroupArgs{
		VpcId: args.VpcId, Description: pulumi.String("Public HTTPS webhook intake"), Tags: tags,
	}, child...)
	if err != nil {
		return intakeRoute{}, err
	}
	taskGroup, err := ec2.NewSecurityGroup(ctx, name+"-receiver-sg", &ec2.SecurityGroupArgs{
		VpcId: args.VpcId, Description: pulumi.String("Webhook intake receiver tasks"), Tags: tags,
	}, child...)
	if err != nil {
		return intakeRoute{}, err
	}
	rules, err := newPeerRules(ctx, name, albGroup.ID(), "receiver", taskGroup.ID(), core.IntakeReceiverPort, name+"-receiver-ingress-alb", child)
	if err != nil {
		return intakeRoute{}, err
	}
	for _, flow := range []struct {
		name, direction string
		group           pulumi.StringInput
	}{
		{"alb-ingress-https", "ingress", albGroup.ID()},
		{"receiver-egress-https", "egress", taskGroup.ID()},
	} {
		rule, err := ec2.NewSecurityGroupRule(ctx, name+"-"+flow.name, &ec2.SecurityGroupRuleArgs{
			Type: pulumi.String(flow.direction), SecurityGroupId: flow.group,
			FromPort: pulumi.Int(443), ToPort: pulumi.Int(443), Protocol: pulumi.String("tcp"),
			CidrBlocks: pulumi.StringArray{pulumi.String("0.0.0.0/0")},
		}, child...)
		if err != nil {
			return intakeRoute{}, err
		}
		rules = append(rules, rule)
	}
	alb, err := lb.NewLoadBalancer(ctx, name+"-alb", &lb.LoadBalancerArgs{
		LoadBalancerType: pulumi.String("application"), Internal: pulumi.Bool(false), EnableHttp2: pulumi.Bool(true),
		DropInvalidHeaderFields: pulumi.Bool(true), SecurityGroups: pulumi.StringArray{albGroup.ID()},
		Subnets: args.PublicSubnetIds, Tags: tags,
	}, child...)
	if err != nil {
		return intakeRoute{}, err
	}
	targets, err := lb.NewTargetGroup(ctx, name+"-targets", &lb.TargetGroupArgs{
		VpcId: args.VpcId, Port: pulumi.Int(core.IntakeReceiverPort), Protocol: pulumi.String("HTTP"), TargetType: pulumi.String("ip"),
		DeregistrationDelay: pulumi.Int(30), Tags: tags,
		HealthCheck: lb.TargetGroupHealthCheckArgs{
			Enabled: pulumi.Bool(true), Path: pulumi.String(core.IntakeReceiverReadyPath), Matcher: pulumi.String("200"),
			HealthyThreshold: pulumi.Int(2), UnhealthyThreshold: pulumi.Int(3),
			Interval: pulumi.Int(10), Timeout: pulumi.Int(3),
		},
	}, child...)
	if err != nil {
		return intakeRoute{}, err
	}
	listener, err := lb.NewListener(ctx, name+"-https", &lb.ListenerArgs{
		LoadBalancerArn: alb.Arn, CertificateArn: args.CertificateArn, Port: pulumi.Int(443), Protocol: pulumi.String("HTTPS"),
		SslPolicy: pulumi.String("ELBSecurityPolicy-TLS13-1-2-2021-06"), Tags: tags,
		DefaultActions: lb.ListenerDefaultActionArray{lb.ListenerDefaultActionArgs{
			Type: pulumi.String("fixed-response"), FixedResponse: lb.ListenerDefaultActionFixedResponseArgs{
				ContentType: pulumi.String("text/plain"), StatusCode: pulumi.String("404"),
			},
		}},
	}, child...)
	if err != nil {
		return intakeRoute{}, err
	}
	route, err := lb.NewListenerRule(ctx, name+"-webhook-routes", &lb.ListenerRuleArgs{
		ListenerArn: listener.Arn, Priority: pulumi.Int(1), Tags: tags,
		Actions: lb.ListenerRuleActionArray{lb.ListenerRuleActionArgs{Type: pulumi.String("forward"), TargetGroupArn: targets.Arn}},
		Conditions: lb.ListenerRuleConditionArray{
			lb.ListenerRuleConditionArgs{HostHeader: lb.ListenerRuleConditionHostHeaderArgs{Values: pulumi.StringArray{pulumi.String(args.Hostname)}}},
			lb.ListenerRuleConditionArgs{HttpRequestMethod: lb.ListenerRuleConditionHttpRequestMethodArgs{Values: pulumi.StringArray{pulumi.String("POST")}}},
			lb.ListenerRuleConditionArgs{PathPattern: lb.ListenerRuleConditionPathPatternArgs{
				Values: pulumi.ToStringArray([]string{"/webhook/" + core.IntakeGitHubRoute, "/webhook/" + core.IntakeSlackRoute}),
			}},
		},
	}, child...)
	if err != nil {
		return intakeRoute{}, err
	}
	return intakeRoute{alb: alb, targets: targets, taskSG: taskGroup.ID(), waits: append(rules, route)}, nil
}
