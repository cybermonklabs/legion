// Package aws holds the components that run Envoy on AWS.
package aws

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/efs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
	"github.com/sjawhar/envoy/infra/nats"
)

const natsServiceType = "envoy-infra:aws:NatsService"

const nfsPort = 2049

// NatsServiceArgs are the inputs of an envoy-infra:aws:NatsService. Only the images and the tailnet
// credentials are required. Every other input names an existing piece or sets a value; left out,
// the component makes the piece or derives the value from its name (resolve).
type NatsServiceArgs struct {
	Authorization *AuthorizationArgs `pulumi:"authorization,optional"`
	ConfigHeader  []string           `pulumi:"configHeader,optional"`
	ServerArgs    []string           `pulumi:"serverArgs,optional"`
	ConfigPath    *string            `pulumi:"configPath,optional"`

	NatsImage              string             `pulumi:"natsImage"`
	TailscaleImage         string             `pulumi:"tailscaleImage"`
	TailnetHostname        string             `pulumi:"tailnetHostname"`
	TailnetTags            []string           `pulumi:"tailnetTags"`
	TailnetClientSecretArn pulumi.StringInput `pulumi:"tailnetClientSecretArn"`
	TailnetEphemeral       bool               `pulumi:"tailnetEphemeral,optional"`

	Region                 string               `pulumi:"region,optional"`
	VpcId                  pulumi.StringInput   `pulumi:"vpcId,optional"`
	SubnetIds              []pulumi.StringInput `pulumi:"subnetIds,optional"`
	SecurityGroupId        pulumi.StringInput   `pulumi:"securityGroupId,optional"`
	Clients                []TaskClientArgs     `pulumi:"clients,optional"`
	IngressCidrBlocks      []string             `pulumi:"ingressCidrBlocks,optional"`
	IngressFromVpcCidr     bool                 `pulumi:"ingressFromVpcCidr,optional"`
	ClusterArn             pulumi.StringInput   `pulumi:"clusterArn,optional"`
	ExecutionRoleArn       pulumi.StringInput   `pulumi:"executionRoleArn,optional"`
	TaskRoleArn            pulumi.StringInput   `pulumi:"taskRoleArn,optional"`
	PermissionsBoundaryArn pulumi.StringInput   `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string               `pulumi:"iamPath,optional"`
	NamePrefix             string               `pulumi:"namePrefix,optional"`

	CloudMapNamespaceId        pulumi.StringInput `pulumi:"cloudMapNamespaceId,optional"`
	CloudMapNamespaceName      pulumi.StringInput `pulumi:"cloudMapNamespaceName,optional"`
	CloudMapServiceName        string             `pulumi:"cloudMapServiceName,optional"`
	CloudMapServiceLogicalName string             `pulumi:"cloudMapServiceLogicalName,optional"`

	Family           string `pulumi:"family,optional"`
	LogGroupName     string `pulumi:"logGroupName,optional"`
	LogRetentionDays *int   `pulumi:"logRetentionDays,optional"`
	Cpu              string `pulumi:"cpu,optional"`
	Memory           string `pulumi:"memory,optional"`
	PlatformVersion  string `pulumi:"platformVersion,optional"`
	EcsExec          bool   `pulumi:"ecsExec,optional"`

	BaseTags                      map[string]string `pulumi:"baseTags,optional"`
	MetricNamespace               string            `pulumi:"metricNamespace,optional"`
	MetricFilterLogicalNamePrefix string            `pulumi:"metricFilterLogicalNamePrefix,optional"`
	WaitForSteadyState            *bool             `pulumi:"waitForSteadyState,optional"`
	Adopt                         bool              `pulumi:"adopt,optional"`
}

// AuthorizationArgs mirror core.Authorization field for field.
type AuthorizationArgs struct {
	Users           []UserArgs            `pulumi:"users"`
	NoAuthUser      string                `pulumi:"noAuthUser,optional"`
	Callout         *nats.AuthCalloutArgs `pulumi:"callout,optional"`
	PrivateProjects bool                  `pulumi:"privateProjects,optional"`
}

// Annotate names the type aws:Authorization in the schema: generated SDKs append Args to an object
// type's name for its input type, so the Go name would reach consumers as AuthorizationArgsArgs.
func (a *AuthorizationArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "Authorization") }

// UserArgs mirror core.User field for field. Its rules are nats:Rules, the type every NATS
// component shares.
type UserArgs struct {
	Name       string          `pulumi:"name"`
	NKey       string          `pulumi:"nkey,optional"`
	Publish    *nats.RulesArgs `pulumi:"publish,optional"`
	Subscribe  *nats.RulesArgs `pulumi:"subscribe,optional"`
	HasSeed    bool            `pulumi:"hasSeed,optional"`
	ClickHouse bool            `pulumi:"clickHouse,optional"`
}

// Annotate names the type aws:User in the schema, for the reason AuthorizationArgs's Annotate gives.
func (u *UserArgs) Annotate(an infer.Annotator) { an.SetToken("aws", "User") }

func (a *AuthorizationArgs) core() *core.Authorization {
	users := make([]core.User, len(a.Users))
	for i, u := range a.Users {
		users[i] = core.User{
			Name: u.Name, NKey: u.NKey, Publish: u.Publish.Core(), Subscribe: u.Subscribe.Core(), HasSeed: u.HasSeed, ClickHouse: u.ClickHouse,
		}
	}
	return &core.Authorization{Users: users, NoAuthUser: a.NoAuthUser, Callout: a.Callout.Core(), PrivateProjects: a.PrivateProjects}
}

// NatsService is Envoy's NATS server on ECS Fargate: JetStream on one EFS file system, a Tailscale
// sidecar serving the client port on the tailnet with its state on another, registered in Cloud Map.
type NatsService struct {
	pulumi.ResourceState
	ServiceArn            pulumi.StringOutput      `pulumi:"serviceArn"`
	ServiceName           pulumi.StringOutput      `pulumi:"serviceName"`
	EfsId                 pulumi.StringOutput      `pulumi:"efsId"`
	LogGroupName          pulumi.StringOutput      `pulumi:"logGroupName"`
	TaskDefinitionArn     pulumi.StringOutput      `pulumi:"taskDefinitionArn"`
	InternalUrl           pulumi.StringOutput      `pulumi:"internalUrl"`
	MetricNamespace       pulumi.StringOutput      `pulumi:"metricNamespace"`
	VpcId                 pulumi.StringOutput      `pulumi:"vpcId"`
	SubnetIds             pulumi.StringArrayOutput `pulumi:"subnetIds"`
	SecurityGroupId       pulumi.StringOutput      `pulumi:"securityGroupId"`
	ClusterArn            pulumi.StringOutput      `pulumi:"clusterArn"`
	CloudMapNamespaceId   pulumi.StringOutput      `pulumi:"cloudMapNamespaceId"`
	CloudMapNamespaceName pulumi.StringOutput      `pulumi:"cloudMapNamespaceName"`
	ExecutionRoleArn      pulumi.StringOutput      `pulumi:"executionRoleArn"`
	TaskRoleArn           pulumi.StringOutput      `pulumi:"taskRoleArn"`
}

// NewNatsService registers the NATS service. Each child is named from name as the reference names
// its root-level resource from envoy-nats, the Cloud Map service by cloudMapServiceLogicalName and
// the metric filters by metricFilterLogicalNamePrefix. It resolves its inputs (resolve), then
// requires an aws provider, and only then registers anything. Each Input it registers from fails
// once it resolves to a value holding a seed (refuseSeedInputs). What the consumer names it runs
// on; what the consumer leaves out it makes, each a child named from name: the network
// (newNetwork), the task's group (newTaskSecurityGroup), the cluster, the namespace and the two
// roles. Reads it makes through its aws provider (the region, the zones, a named VPC's CIDR) go
// through the component, so they take the provider the consumer passed.
func NewNatsService(ctx *pulumi.Context, name string, args *NatsServiceArgs, opts ...pulumi.ResourceOption) (*NatsService, error) {
	if err := refuseSeededName(natsServiceType, name); err != nil {
		return nil, err
	}
	s, err := args.resolve(name)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", natsServiceType, name, err)
	}
	if err := providers.Require(ctx.Context(), natsServiceType, "aws", opts...); err != nil {
		return nil, err
	}
	if err := requirePatchedAWS(ctx.Context(), opts...); err != nil {
		return nil, fmt.Errorf("%s %s: %w", natsServiceType, name, err)
	}
	checked := *args
	refuseSeedInputs(&checked, natsServiceType+" "+name)
	args = &checked

	comp := &NatsService{}
	if err := ctx.RegisterComponentResource(natsServiceType, name, comp, opts...); err != nil {
		return nil, err
	}
	child := childOptions(comp, args.Adopt)
	invoke := pulumi.Parent(comp)
	roles := roleSettings{boundary: args.PermissionsBoundaryArn, path: args.IamPath, namePrefix: args.NamePrefix}
	tags := func(service string) pulumi.StringMap { return serviceTags(args.BaseTags, service) }

	network, err := resolveTaskNetwork(ctx, name, args.VpcId, args.SubnetIds, tags(name), child, invoke)
	if err != nil {
		return nil, err
	}
	var taskGroup pulumi.StringOutput
	var groupRules []pulumi.Resource
	if args.SecurityGroupId != nil {
		taskGroup = args.SecurityGroupId.ToStringOutput()
	} else {
		taskGroup, groupRules, err = newTaskSecurityGroup(ctx, name, "The NATS task of "+name, network.vpcId, taskIngress{
			ports: []int{rendering.NatsClientPort}, vpcCidr: network.ingressVpcCidr(ctx, invoke, args.IngressFromVpcCidr),
			cidrBlocks: args.IngressCidrBlocks, clients: args.Clients,
		}, tags(name), child)
		if err != nil {
			return nil, err
		}
	}
	place := filesystemPlace{vpcId: network.vpcId, subnets: network.subnets, taskGroup: taskGroup}

	data, err := newFileSystem(ctx, name, "efs", tags(name), place, child, fileSystemShape{
		groupDescription: "EFS mount targets for NATS JetStream storage",
		groupTags:        tags(name + "-efs"),
		ruleNames:        [2]string{name + "-efs-ingress", name + "-nfs-egress"},
		owner:            1000,
		root:             "/nats-data",
		permissions:      "755",
		accessPointTags:  tags(name),
	})
	if err != nil {
		return nil, err
	}

	logGroup, err := newLogGroup(ctx, name+"-log-group", s.logGroupName, s.logRetentionDays, tags(name), child)
	if err != nil {
		return nil, err
	}

	tsnet, err := newFileSystem(ctx, name, "tsnet-efs", tags(name+"-tsnet"), place, child, fileSystemShape{
		groupDescription: "EFS mount targets for " + name + " tsnet state",
		groupTags:        tags(name + "-tsnet-efs"),
		ruleNames:        [2]string{name + "-tsnet-efs-ingress", name + "-tsnet-nfs-egress"},
		owner:            0,
		root:             "/tsnet-state",
		permissions:      "700",
		accessPointTags:  tags(name + "-tsnet-ap"),
	})
	if err != nil {
		return nil, err
	}

	var roleWaits []pulumi.Resource
	var executionRole pulumi.StringOutput
	if args.ExecutionRoleArn != nil {
		executionRole = args.ExecutionRoleArn.ToStringOutput()
	} else {
		role, waits, err := newTaskRole(ctx, name+"-execution-role", roles, []string{ecsTaskExecutionPolicy}, tags(name), child)
		if err != nil {
			return nil, err
		}
		read, err := newInlinePolicy(ctx, name+"-execution-tailnet-oauth-read", role.Name,
			args.TailnetClientSecretArn.ToStringOutput().ApplyT(rendering.SecretReadPolicy).(pulumi.StringOutput), child)
		if err != nil {
			return nil, err
		}
		executionRole, roleWaits = role.Arn, append(append(roleWaits, waits...), read)
	}
	var taskRole pulumi.StringOutput
	if args.TaskRoleArn != nil {
		taskRole = args.TaskRoleArn.ToStringOutput()
	} else {
		role, waits, err := newTaskRole(ctx, name+"-task-role", roles, nil, tags(name), child)
		if err != nil {
			return nil, err
		}
		write, err := newInlinePolicy(ctx, name+"-task-efs-write", role.Name,
			pulumi.All(data.fileSystem.Arn, tsnet.fileSystem.Arn).ApplyT(func(arns []any) string {
				return efsWritePolicy([]string{arns[0].(string), arns[1].(string)})
			}).(pulumi.StringOutput), child)
		if err != nil {
			return nil, err
		}
		taskRole, roleWaits = role.Arn, append(append(roleWaits, waits...), write)
		if args.EcsExec {
			exec, err := newInlinePolicy(ctx, name+"-task-ecs-exec", role.Name, pulumi.String(ecsExecPolicy), child)
			if err != nil {
				return nil, err
			}
			roleWaits = append(roleWaits, exec)
		}
	}

	region := resolveRegion(ctx, args.Region, invoke)
	definitions := pulumi.All(logGroup.Name, args.TailnetClientSecretArn, region).ApplyT(func(v []any) string {
		logGroupName, tailnetSecretArn, region := v[0].(string), v[1].(string), v[2].(string)
		return rendering.NatsContainerDefinitions(rendering.NatsContainers{
			NatsImage:        args.NatsImage,
			Launch:           s.launch,
			TailscaleImage:   args.TailscaleImage,
			TailnetHostname:  args.TailnetHostname,
			TailnetTags:      args.TailnetTags,
			TailnetEphemeral: args.TailnetEphemeral,
			TailnetSecretArn: tailnetSecretArn,
			LogGroup:         logGroupName,
			Region:           region,
			EcsExec:          args.EcsExec,
		})
	}).(pulumi.StringOutput)
	taskArgs := fargateTask{
		family: s.family, cpu: s.cpu, memory: s.memory,
		executionRoleArn: executionRole, taskRoleArn: taskRole,
		containerDefinitions: definitions, tags: tags(name),
	}.args()
	taskArgs.Volumes = ecs.TaskDefinitionVolumeArray{
		data.volume("nats-data"),
		tsnet.volume("tsnet-state"),
	}
	taskOpts := child
	if len(roleWaits) > 0 {
		taskOpts = append(slices.Clip(child), pulumi.DependsOn(roleWaits))
	}
	task, err := ecs.NewTaskDefinition(ctx, name+"-task", taskArgs, taskOpts...)
	if err != nil {
		return nil, err
	}

	ns, err := resolveNamespace(ctx, name, args.CloudMapNamespaceId, args.CloudMapNamespaceName, network.vpcId, tags(name), child)
	if err != nil {
		return nil, err
	}
	cloudMap, err := servicediscovery.NewService(ctx, s.cloudMapLogicalName, &servicediscovery.ServiceArgs{
		Name:        pulumi.String(s.cloudMapServiceName),
		NamespaceId: ns.id,
		DnsConfig: servicediscovery.ServiceDnsConfigArgs{
			NamespaceId:   ns.id,
			RoutingPolicy: pulumi.String("MULTIVALUE"),
			DnsRecords: servicediscovery.ServiceDnsConfigDnsRecordArray{
				servicediscovery.ServiceDnsConfigDnsRecordArgs{Type: pulumi.String("A"), Ttl: pulumi.Int(10)},
			},
		},
		HealthCheckCustomConfig: servicediscovery.ServiceHealthCheckCustomConfigArgs{},
		Tags:                    tags(name),
	}, child...)
	if err != nil {
		return nil, err
	}

	cluster, err := resolveCluster(ctx, name, args.ClusterArn, tags(name), child)
	if err != nil {
		return nil, err
	}

	serviceArgs := &ecs.ServiceArgs{
		Cluster:                         cluster,
		TaskDefinition:                  task.Arn,
		DesiredCount:                    pulumi.Int(1),
		LaunchType:                      pulumi.String("FARGATE"),
		PlatformVersion:                 pulumi.String(s.platformVersion),
		AvailabilityZoneRebalancing:     pulumi.String("DISABLED"),
		DeploymentMaximumPercent:        pulumi.Int(100),
		DeploymentMinimumHealthyPercent: pulumi.Int(0),
		EnableExecuteCommand:            pulumi.Bool(args.EcsExec),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets:        pulumi.StringArray(network.subnets),
			SecurityGroups: pulumi.StringArray{taskGroup},
			AssignPublicIp: pulumi.Bool(false),
		},
		ServiceRegistries: ecs.ServiceServiceRegistriesArgs{RegistryArn: cloudMap.Arn},
		Tags:              tags(name),
	}
	if args.WaitForSteadyState != nil {
		serviceArgs.WaitForSteadyState = pulumi.Bool(*args.WaitForSteadyState)
	}
	waits := append(append(data.ready(), tsnet.ready()...), network.egress()...)
	waits = append(waits, groupRules...)
	service, err := ecs.NewService(ctx, name+"-service", serviceArgs,
		append(slices.Clip(child), pulumi.DependsOn(waits))...)
	if err != nil {
		return nil, err
	}

	for _, filter := range rendering.NatsMetricFilters(s.filterPrefix, s.metricNamespace) {
		if err := newMetricFilter(ctx, filter, logGroup.Name, child); err != nil {
			return nil, err
		}
	}

	comp.ServiceArn = service.ID().ToStringOutput()
	comp.ServiceName = service.Name
	comp.EfsId = data.fileSystem.ID().ToStringOutput()
	comp.LogGroupName = logGroup.Name
	comp.TaskDefinitionArn = task.Arn
	comp.InternalUrl = pulumi.Sprintf("nats://%s.%s:%d", cloudMap.Name, ns.name, rendering.NatsClientPort)
	comp.MetricNamespace = pulumi.String(s.metricNamespace).ToStringOutput()
	comp.VpcId, comp.SubnetIds = network.exported()
	comp.SecurityGroupId = taskGroup
	comp.ClusterArn = cluster
	comp.CloudMapNamespaceId, comp.CloudMapNamespaceName = ns.id, ns.name
	comp.ExecutionRoleArn, comp.TaskRoleArn = executionRole, taskRole
	return comp, nil
}

var defaultNatsServerArgs = []string{"--jetstream", "--store_dir", "/data", "--port", "4222", "--http_port", "8222"}

type natsSettings struct {
	launch                                                         rendering.Launch
	cloudMapServiceName, cloudMapLogicalName, family, logGroupName string
	filterPrefix, cpu, memory, platformVersion, metricNamespace    string
	logRetentionDays                                               int
}

func (args *NatsServiceArgs) resolve(name string) (natsSettings, error) {
	launch, err := args.validate()
	if err != nil {
		return natsSettings{}, err
	}
	if err := checkRoleNames(name, madeRoles(args.ExecutionRoleArn == nil, args.TaskRoleArn == nil), args.NamePrefix); err != nil {
		return natsSettings{}, err
	}
	if err := checkCloudMapNames(name, args.CloudMapServiceName != "", args.CloudMapNamespaceId == nil); err != nil {
		return natsSettings{}, err
	}
	return natsSettings{
		launch:              launch,
		cloudMapServiceName: cmp.Or(args.CloudMapServiceName, name),
		cloudMapLogicalName: cmp.Or(args.CloudMapServiceLogicalName, name+"-cloudmap"),
		family:              cmp.Or(args.Family, name),
		logGroupName:        cmp.Or(args.LogGroupName, "/ecs/"+name),
		filterPrefix:        cmp.Or(args.MetricFilterLogicalNamePrefix, name),
		cpu:                 cmp.Or(args.Cpu, "512"),
		memory:              cmp.Or(args.Memory, "1024"),
		platformVersion:     cmp.Or(args.PlatformVersion, "LATEST"),
		metricNamespace:     cmp.Or(args.MetricNamespace, "Envoy/"+name),
		logRetentionDays:    orInt(args.LogRetentionDays, defaultLogRetentionDays),
	}, nil
}

func (args *NatsServiceArgs) validate() (rendering.Launch, error) {
	if err := seededPlainInput(*args); err != nil {
		return rendering.Launch{}, err
	}
	owner := rendering.Owner{Name: "authorization", Present: args.Authorization != nil, Absent: "which is not given"}
	if err := rendering.CheckOwnedInputs([]rendering.OwnedInput{
		{Owner: owner, Field: "configHeader", Given: args.ConfigHeader != nil, Set: args.ConfigHeader != nil},
		{Owner: owner, Field: "configPath", Given: args.ConfigPath != nil, Set: args.ConfigPath != nil && *args.ConfigPath != ""},
	}); err != nil {
		return rendering.Launch{}, err
	}
	var authorization *core.Authorization
	configPath := ""
	if args.Authorization != nil {
		authorization, configPath = args.Authorization.core(), *args.ConfigPath
	}
	serverArgs := args.ServerArgs
	if serverArgs == nil {
		serverArgs = defaultNatsServerArgs
	}
	launch, err := rendering.NatsLaunch(authorization, args.ConfigHeader, serverArgs, configPath)
	if err != nil {
		return rendering.Launch{}, err
	}
	if len(args.SubnetIds) == 0 && (args.VpcId != nil || args.SecurityGroupId != nil) {
		return rendering.Launch{}, core.InputErrorf("subnetIds", "subnetIds names no subnet: each file system needs a mount target where the task runs")
	}
	if len(args.SubnetIds) > 0 && args.VpcId == nil {
		return rendering.Launch{}, core.InputErrorf("subnetIds", "subnetIds is given without vpcId, the VPC the file systems' groups are in: give both, or neither for the component's own network")
	}
	if err := validateTaskIngress(len(args.SubnetIds), args.SecurityGroupId, args.Clients, args.IngressCidrBlocks, args.IngressFromVpcCidr); err != nil {
		return rendering.Launch{}, err
	}
	if err := checkBothOrNeither("cloudMapNamespaceId", args.CloudMapNamespaceId != nil, "cloudMapNamespaceName", args.CloudMapNamespaceName != nil); err != nil {
		return rendering.Launch{}, err
	}
	if len(args.TailnetTags) == 0 {
		return rendering.Launch{}, core.InputErrorf("tailnetTags", "tailnetTags names no tag: an auth key made from an OAuth client must advertise one")
	}
	if err := checkRoleSettings(args.ExecutionRoleArn == nil || args.TaskRoleArn == nil, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return rendering.Launch{}, err
	}
	if err := refuseServiceTag(args.BaseTags); err != nil {
		return rendering.Launch{}, err
	}
	return launch, nil
}

type filesystemPlace struct {
	vpcId     pulumi.StringOutput
	subnets   []pulumi.StringInput
	taskGroup pulumi.StringOutput
}

type fileSystemShape struct {
	groupDescription string
	groupTags        pulumi.StringMap
	ruleNames        [2]string
	owner            int
	root             string
	permissions      string
	accessPointTags  pulumi.StringMap
}

type fileSystem struct {
	fileSystem   *efs.FileSystem
	accessPoint  *efs.AccessPoint
	mountTargets []pulumi.Resource
	rules        []pulumi.Resource
}

func (f *fileSystem) ready() []pulumi.Resource {
	return append(slices.Clip(f.mountTargets), f.rules...)
}

func newFileSystem(ctx *pulumi.Context, name, infix string, tags pulumi.StringMap, place filesystemPlace,
	child []pulumi.ResourceOption, shape fileSystemShape,
) (*fileSystem, error) {
	prefix := name + "-" + infix
	fs, err := efs.NewFileSystem(ctx, prefix, &efs.FileSystemArgs{
		Encrypted:       pulumi.Bool(true),
		PerformanceMode: pulumi.String("generalPurpose"),
		ThroughputMode:  pulumi.String("elastic"),
		Tags:            tags,
	}, child...)
	if err != nil {
		return nil, err
	}
	group, err := ec2.NewSecurityGroup(ctx, prefix+"-sg", &ec2.SecurityGroupArgs{
		VpcId:       place.vpcId,
		Description: pulumi.String(shape.groupDescription),
		Tags:        shape.groupTags,
	}, child...)
	if err != nil {
		return nil, err
	}
	result := &fileSystem{fileSystem: fs}
	for _, rule := range []struct {
		name, direction string
		group, source   pulumi.StringInput
	}{
		{shape.ruleNames[0], "ingress", group.ID(), place.taskGroup},
		{shape.ruleNames[1], "egress", place.taskGroup, group.ID()},
	} {
		r, err := ec2.NewSecurityGroupRule(ctx, rule.name, &ec2.SecurityGroupRuleArgs{
			Type:                  pulumi.String(rule.direction),
			SecurityGroupId:       rule.group,
			FromPort:              pulumi.Int(nfsPort),
			ToPort:                pulumi.Int(nfsPort),
			Protocol:              pulumi.String("tcp"),
			SourceSecurityGroupId: rule.source,
		}, child...)
		if err != nil {
			return nil, err
		}
		result.rules = append(result.rules, r)
	}
	for i, subnet := range place.subnets {
		target, err := efs.NewMountTarget(ctx, prefix+"-mt-"+strconv.Itoa(i), &efs.MountTargetArgs{
			FileSystemId:   fs.ID(),
			SubnetId:       subnet,
			SecurityGroups: pulumi.StringArray{group.ID()},
		}, child...)
		if err != nil {
			return nil, err
		}
		result.mountTargets = append(result.mountTargets, target)
	}
	result.accessPoint, err = efs.NewAccessPoint(ctx, prefix+"-ap", &efs.AccessPointArgs{
		FileSystemId: fs.ID(),
		PosixUser:    efs.AccessPointPosixUserArgs{Uid: pulumi.Int(shape.owner), Gid: pulumi.Int(shape.owner)},
		RootDirectory: efs.AccessPointRootDirectoryArgs{
			Path: pulumi.String(shape.root),
			CreationInfo: efs.AccessPointRootDirectoryCreationInfoArgs{
				OwnerUid:    pulumi.Int(shape.owner),
				OwnerGid:    pulumi.Int(shape.owner),
				Permissions: pulumi.String(shape.permissions),
			},
		},
		Tags: shape.accessPointTags,
	}, child...)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (f *fileSystem) volume(name string) ecs.TaskDefinitionVolumeArgs {
	return ecs.TaskDefinitionVolumeArgs{
		Name: pulumi.String(name),
		EfsVolumeConfiguration: ecs.TaskDefinitionVolumeEfsVolumeConfigurationArgs{
			FileSystemId:      f.fileSystem.ID(),
			TransitEncryption: pulumi.String("ENABLED"),
			AuthorizationConfig: ecs.TaskDefinitionVolumeEfsVolumeConfigurationAuthorizationConfigArgs{
				AccessPointId: f.accessPoint.ID(),
				Iam:           pulumi.String("DISABLED"),
			},
		},
	}
}
