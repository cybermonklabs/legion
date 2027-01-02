package aws

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/efs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	awsvpc "github.com/pulumi/pulumi-aws/sdk/v7/go/aws/vpc"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/aws/rendering"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

type natsMember struct {
	name, suffix string
	data, tsnet  *fileSystem
	task         *ecs.TaskDefinition
	service      *ecs.Service
	clientURL    pulumi.StringOutput
}

func natsPeerSuffix(index int) string {
	return "-" + strconv.Itoa(index)
}

func newNatsMemberStorage(ctx *pulumi.Context, name string, index int, place filesystemPlace,
	tags func(string) pulumi.StringMap, adopted []pulumi.ResourceOption, parent pulumi.ResourceOption,
) (natsMember, error) {
	member := natsMember{name: name}
	child := []pulumi.ResourceOption{parent}
	if index == 0 {
		child = adopted
	} else {
		member.suffix = natsPeerSuffix(index)
		member.name += member.suffix
	}
	name = member.name
	data, err := newFileSystem(ctx, name, "efs", tags(name), place, child, fileSystemShape{
		groupDescription: "EFS mount targets for NATS JetStream storage",
		groupTags:        tags(name + "-efs"), ruleNames: [2]string{name + "-efs-ingress", name + "-nfs-egress"},
		owner: 1000, root: "/nats-data", permissions: "755", accessPointTags: tags(name), protect: true,
	})
	if err != nil {
		return natsMember{}, err
	}
	if _, err := efs.NewBackupPolicy(ctx, name+"-efs-backup", &efs.BackupPolicyArgs{
		FileSystemId: data.fileSystem.ID(),
		BackupPolicy: efs.BackupPolicyBackupPolicyArgs{Status: pulumi.String("ENABLED")},
	}, parent, pulumi.Protect(true), pulumi.RetainOnDelete(true)); err != nil {
		return natsMember{}, err
	}
	member.data = data
	member.tsnet, err = newFileSystem(ctx, name, "tsnet-efs", tags(name+"-tsnet"), place, child, fileSystemShape{
		groupDescription: "EFS mount targets for " + name + " tsnet state",
		groupTags:        tags(name + "-tsnet-efs"), ruleNames: [2]string{name + "-tsnet-efs-ingress", name + "-tsnet-nfs-egress"},
		owner: 0, root: "/tsnet-state", permissions: "700", accessPointTags: tags(name + "-tsnet-ap"),
	})
	return member, err
}

type natsMemberDeployment struct {
	cluster, region, routePasswordARN, logGroup, executionRole, taskRole pulumi.StringOutput
	ns                                                                   namespace
	net                                                                  taskNetwork
	taskGroups                                                           pulumi.StringArray
	targetGroups                                                         []pulumi.StringInput
	waits, roleWaits                                                     []pulumi.Resource
}

func (d natsMemberDeployment) deployMembers(ctx *pulumi.Context, s natsSettings, args *NatsServiceArgs, members []natsMember,
	tags func(string) pulumi.StringMap, adopted []pulumi.ResourceOption, parent pulumi.ResourceOption,
) error {
	for i := range members {
		member := &members[i]
		endpoint := s.cloudMapServiceName + member.suffix
		logicalEndpoint := s.cloudMapLogicalName + member.suffix
		child := []pulumi.ResourceOption{parent}
		if i == 0 {
			child = adopted
		}
		cloudMap, err := servicediscovery.NewService(ctx, logicalEndpoint, &servicediscovery.ServiceArgs{
			Name: pulumi.String(endpoint), NamespaceId: d.ns.id,
			DnsConfig: servicediscovery.ServiceDnsConfigArgs{
				NamespaceId: d.ns.id, RoutingPolicy: pulumi.String("MULTIVALUE"),
				DnsRecords: servicediscovery.ServiceDnsConfigDnsRecordArray{
					servicediscovery.ServiceDnsConfigDnsRecordArgs{Type: pulumi.String("A"), Ttl: pulumi.Int(10)},
				},
			},
			HealthCheckCustomConfig: servicediscovery.ServiceHealthCheckCustomConfigArgs{},
			Tags:                    tags(member.name),
		}, child...)
		if err != nil {
			return err
		}
		var routes []string
		clusterName := ""
		if len(members) > 1 {
			clusterName = members[0].name
			for j, peer := range members {
				if j != i {
					routes = append(routes, s.cloudMapServiceName+peer.suffix)
				}
			}
		}
		websocketHost := ""
		if args.Websocket != nil {
			websocketHost = args.Websocket.Hostname
		}
		definitions := pulumi.All(d.logGroup, args.TailnetClientSecretArn, d.region, d.ns.name, d.routePasswordARN).ApplyT(func(v []any) (string, error) {
			namespace := v[3].(string)
			peers := make([]string, len(routes))
			for j, route := range routes {
				peers[j] = route + "." + namespace
			}
			launch, err := s.launch.Member(rendering.NatsMemberConfig{
				Name:    cmp.Or(args.PrimaryServerName, args.TailnetHostname) + member.suffix,
				Primary: i == 0, Cluster: clusterName, Routes: peers, WebsocketHost: websocketHost,
				MaxFileStoreGb: s.maxFileStoreGb, SyncAlways: args.SyncAlways,
			})
			if err != nil {
				return "", err
			}
			return rendering.NatsContainerDefinitions(rendering.NatsContainers{
				NatsImage: args.NatsImage, Launch: launch,
				TailscaleImage: args.TailscaleImage, TailnetHostname: args.TailnetHostname + member.suffix,
				TailnetTags: args.TailnetTags, TailnetEphemeral: args.TailnetEphemeral, TailnetSecretArn: v[1].(string),
				LogGroup: v[0].(string), Region: v[2].(string), EcsExec: args.EcsExec,
				GoMemoryLimit: s.goMemoryLimit, RoutePasswordSecretArn: v[4].(string), Websocket: websocketHost != "",
			}), nil
		}).(pulumi.StringOutput)
		taskArgs := fargateTask{
			family: s.family + member.suffix, cpu: s.cpu, memory: s.memory,
			executionRoleArn: d.executionRole, taskRoleArn: d.taskRole,
			containerDefinitions: definitions, tags: tags(member.name),
		}.args()
		taskArgs.Volumes = ecs.TaskDefinitionVolumeArray{member.data.volume("nats-data"), member.tsnet.volume("tsnet-state")}
		member.task, err = ecs.NewTaskDefinition(ctx, member.name+"-task", taskArgs,
			append(slices.Clip(child), pulumi.DependsOn(d.roleWaits))...)
		if err != nil {
			return err
		}

		waits := append(member.data.ready(), member.tsnet.ready()...)
		waits = append(waits, d.waits...)
		revision := member.task.Arn
		if i > 0 {
			waits = append(waits, members[i-1].service)
			previous := members[i-1]
			revision = pulumi.All(revision, previous.task.Arn, previous.service.TaskDefinition.Elem()).ApplyT(func(v []any) (string, error) {
				if v[1] != v[2] {
					return "", fmt.Errorf("ECS service %s reported NATS revision %q after waiting for %q", previous.name+"-service", v[2], v[1])
				}
				return v[0].(string), nil
			}).(pulumi.StringOutput)
		}
		var targetGroup pulumi.StringInput
		if i < len(d.targetGroups) {
			targetGroup = d.targetGroups[i]
		}
		member.service, err = d.newService(ctx, s, args, member, revision, targetGroup, cloudMap, tags(member.name), waits, child)
		if err != nil {
			return err
		}
		member.clientURL = pulumi.Sprintf("nats://%s.%s:%d", cloudMap.Name, d.ns.name, rendering.NatsClientPort)
	}
	return nil
}

func (d natsMemberDeployment) newService(ctx *pulumi.Context, s natsSettings, args *NatsServiceArgs, member *natsMember,
	revision, targetGroup pulumi.StringInput, cloudMap *servicediscovery.Service, tags pulumi.StringMap, waits []pulumi.Resource, child []pulumi.ResourceOption,
) (*ecs.Service, error) {
	name := member.name + "-service"
	serviceArgs := &ecs.ServiceArgs{
		Name: pulumi.String(name), Cluster: d.cluster, TaskDefinition: revision,
		DesiredCount: pulumi.Int(1), LaunchType: pulumi.String("FARGATE"), PlatformVersion: pulumi.String(s.platformVersion),
		AvailabilityZoneRebalancing: pulumi.String("DISABLED"), DeploymentMaximumPercent: pulumi.Int(100),
		DeploymentMinimumHealthyPercent: pulumi.Int(0), EnableExecuteCommand: pulumi.Bool(args.EcsExec),
		DeploymentCircuitBreaker:      ecs.ServiceDeploymentCircuitBreakerArgs{Enable: pulumi.Bool(true), Rollback: pulumi.Bool(true)},
		HealthCheckGracePeriodSeconds: pulumi.Int(int(core.NATSStoreStartup / time.Second)),
		WaitForSteadyState:            pulumi.Bool(args.WaitForSteadyState == nil || *args.WaitForSteadyState),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: pulumi.StringArray(d.net.subnets), SecurityGroups: d.taskGroups, AssignPublicIp: pulumi.Bool(false),
		},
		ServiceRegistries: ecs.ServiceServiceRegistriesArgs{RegistryArn: cloudMap.Arn}, Tags: tags,
	}
	if targetGroup != nil {
		serviceArgs.LoadBalancers = ecs.ServiceLoadBalancerArray{ecs.ServiceLoadBalancerArgs{
			TargetGroupArn: targetGroup, ContainerName: pulumi.String("nats"), ContainerPort: pulumi.Int(rendering.NatsWebsocketPort),
		}}
	}
	wait := core.NATSDeploymentWait.String()
	opts := append(slices.Clip(child), pulumi.DependsOn(waits), pulumi.Timeouts(&pulumi.CustomTimeouts{Create: wait, Update: wait}))
	if member.suffix == "" {
		opts = append(opts, pulumi.IgnoreChanges([]string{"name"}))
	}
	return ecs.NewService(ctx, name, serviceArgs, opts...)
}

func newNatsRouteGroup(ctx *pulumi.Context, name string, vpc pulumi.StringInput, tags pulumi.StringMap, opts ...pulumi.ResourceOption) (pulumi.IDOutput, []pulumi.Resource, error) {
	group, err := ec2.NewSecurityGroup(ctx, name+"-routes-sg", &ec2.SecurityGroupArgs{
		VpcId: vpc, Description: pulumi.String("Private NATS server routes"), Tags: tags,
	}, opts...)
	if err != nil {
		return pulumi.IDOutput{}, nil, err
	}
	var waits []pulumi.Resource
	for _, direction := range []string{"ingress", "egress"} {
		rule, err := natsGroupRule(ctx, name+"-routes-"+direction, direction, rendering.NatsRoutePort, group.ID(), group.ID(), opts...)
		if err != nil {
			return pulumi.IDOutput{}, nil, err
		}
		waits = append(waits, rule)
	}
	return group.ID(), waits, nil
}

func natsGroupRule(ctx *pulumi.Context, name, direction string, port int, group, other pulumi.StringInput, opts ...pulumi.ResourceOption) (*ec2.SecurityGroupRule, error) {
	return ec2.NewSecurityGroupRule(ctx, name, &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String(direction), SecurityGroupId: group, SourceSecurityGroupId: other,
		FromPort: pulumi.Int(port), ToPort: pulumi.Int(port), Protocol: pulumi.String("tcp"),
	}, opts...)
}

func checkedNatsClientGroup(ctx *pulumi.Context, group pulumi.StringInput, invoke pulumi.InvokeOption, privatePorts ...int) pulumi.StringOutput {
	return group.ToStringOutput().ApplyT(func(id string) (string, error) {
		if len(privatePorts) == 0 {
			return id, nil
		}
		rules, err := awsvpc.GetSecurityGroupRules(ctx, &awsvpc.GetSecurityGroupRulesArgs{
			Filters: []awsvpc.GetSecurityGroupRulesFilter{{Name: "group-id", Values: []string{id}}},
		}, invoke)
		if err != nil {
			return "", fmt.Errorf("read the supplied NATS client security group's rules: %w", err)
		}
		for _, ruleID := range rules.Ids {
			rule, err := awsvpc.GetSecurityGroupRule(ctx, &awsvpc.GetSecurityGroupRuleArgs{SecurityGroupRuleId: &ruleID}, invoke)
			if err != nil {
				return "", fmt.Errorf("read a NATS client security group's rule: %w", err)
			}
			if rule.IsEgress {
				continue
			}
			for _, port := range privatePorts {
				if rule.IpProtocol == "-1" || ((rule.IpProtocol == "tcp" || rule.IpProtocol == "6") && rule.FromPort <= port && port <= rule.ToPort) {
					return "", core.InputErrorf("securityGroupId", "the supplied client security group admits TCP port %d, which is reserved for the NATS member network", port)
				}
			}
		}
		return id, nil
	}).(pulumi.StringOutput)
}

func natsMembersURLs(members []natsMember, provisioned pulumi.Resource) pulumi.StringArrayOutput {
	deps := make([]any, 0, len(members)*2+1)
	for _, member := range members {
		deps = append(deps, member.clientURL, member.service.ID())
	}
	if provisioned != nil {
		deps = append(deps, provisioned.URN())
	}
	return pulumi.All(deps...).ApplyT(func(v []any) []string {
		urls := make([]string, len(members))
		for i := range urls {
			urls[i] = v[i*2].(string)
		}
		return urls
	}).(pulumi.StringArrayOutput)
}
