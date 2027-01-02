package aws

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/efs"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

const natsServiceType = "envoy-infra:aws:NatsService"

const nfsPort = 2049

type NatsServiceArgs struct {
	Authorization *AuthorizationArgs `pulumi:"authorization,optional"`
	ConfigHeader  []string           `pulumi:"configHeader,optional"`
	ServerArgs    []string           `pulumi:"serverArgs,optional"`
	ConfigPath    *string            `pulumi:"configPath,optional"`

	NatsImage              string             `pulumi:"natsImage,optional"`
	TailscaleImage         string             `pulumi:"tailscaleImage"`
	TailnetHostname        string             `pulumi:"tailnetHostname"`
	TailnetTags            []string           `pulumi:"tailnetTags"`
	TailnetClientSecretArn pulumi.StringInput `pulumi:"tailnetClientSecretArn"`
	TailnetEphemeral       bool               `pulumi:"tailnetEphemeral,optional"`

	NatsReplicas           *int               `pulumi:"natsReplicas,optional"`
	RoutePasswordSecretArn pulumi.StringInput `pulumi:"routePasswordSecretArn,optional"`
	PrimaryServerName      string             `pulumi:"primaryServerName,optional"`
	MaxFileStoreGb         *int               `pulumi:"maxFileStoreGb,optional"`
	StreamMaxBytes         *int               `pulumi:"streamMaxBytes,optional"`
	SyncAlways             bool               `pulumi:"syncAlways,optional"`
	Websocket              *NatsWebsocketArgs `pulumi:"websocket,optional"`
	Topology               *NatsTopologyArgs  `pulumi:"topology,optional"`
	AlarmTopicArn          pulumi.StringInput `pulumi:"alarmTopicArn,optional"`
	AlarmTopicEncryption   string             `pulumi:"alarmTopicEncryption,optional"`
	Administrators         []string           `pulumi:"administrators,optional"`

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

func (a *NatsServiceArgs) Annotate(an infer.Annotator) {
	an.Describe(&a.Authorization, "Required at runtime. Include at least one user with a public NKey. Every publish or subscribe allow subject for noAuthUser must start with a literal subject token, and noAuthUser is refused beside callout.")
}

type NatsService struct {
	pulumi.ResourceState
	ServiceArn            pulumi.StringOutput      `pulumi:"serviceArn"`
	ServiceName           pulumi.StringOutput      `pulumi:"serviceName"`
	EfsId                 pulumi.StringOutput      `pulumi:"efsId"`
	LogGroupName          pulumi.StringOutput      `pulumi:"logGroupName"`
	TaskDefinitionArn     pulumi.StringOutput      `pulumi:"taskDefinitionArn"`
	InternalUrl           pulumi.StringOutput      `pulumi:"internalUrl"`
	InternalUrls          pulumi.StringArrayOutput `pulumi:"internalUrls"`
	NatsReplicas          pulumi.IntOutput         `pulumi:"natsReplicas"`
	ServerNames           pulumi.StringArrayOutput `pulumi:"serverNames"`
	WebsocketUrl          pulumi.StringOutput      `pulumi:"websocketUrl"`
	WebsocketDnsName      pulumi.StringOutput      `pulumi:"websocketDnsName"`
	AlarmTopicArn         pulumi.StringOutput      `pulumi:"alarmTopicArn"`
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
	if args.Topology != nil {
		if err := providers.Require(ctx.Context(), natsServiceType, "command", opts...); err != nil {
			return nil, err
		}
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
		var privatePorts []int
		if s.replicas > 1 {
			privatePorts = append(privatePorts, rendering.NatsRoutePort)
		}
		if args.Websocket != nil {
			privatePorts = append(privatePorts, rendering.NatsWebsocketPort)
		}
		taskGroup = checkedNatsClientGroup(ctx, args.SecurityGroupId, invoke, privatePorts...)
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

	members := make([]natsMember, s.replicas)
	for i := range members {
		members[i], err = newNatsMemberStorage(ctx, name, i, place, tags, child, pulumi.Parent(comp))
		if err != nil {
			return nil, err
		}
	}

	logGroup, err := newLogGroup(ctx, name+"-log-group", s.logGroupName, s.logRetentionDays, tags(name), child)
	if err != nil {
		return nil, err
	}

	region := resolveRegion(ctx, args.Region, invoke)
	routePasswordARN := pulumi.String("").ToStringOutput()
	if args.RoutePasswordSecretArn != nil {
		routePasswordARN = checkedRouteSecretARN(args.RoutePasswordSecretArn, args.TailnetClientSecretArn, region)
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
		if args.RoutePasswordSecretArn != nil {
			readRoutes, err := newInlinePolicy(ctx, name+"-execution-route-password-read", role.Name,
				routePasswordARN.ApplyT(rendering.SecretReadPolicy).(pulumi.StringOutput), []pulumi.ResourceOption{pulumi.Parent(comp)})
			if err != nil {
				return nil, err
			}
			roleWaits = append(roleWaits, readRoutes)
		}
	}
	var taskRole pulumi.StringOutput
	if args.TaskRoleArn != nil {
		taskRole = args.TaskRoleArn.ToStringOutput()
	} else {
		role, waits, err := newTaskRole(ctx, name+"-task-role", roles, nil, tags(name), child)
		if err != nil {
			return nil, err
		}
		stores := make([]any, 0, 2*len(members))
		for _, member := range members {
			stores = append(stores, member.data.fileSystem.Arn, member.tsnet.fileSystem.Arn)
		}
		write, err := newInlinePolicy(ctx, name+"-task-efs-write", role.Name,
			pulumi.All(stores...).ApplyT(func(values []any) string {
				arns := make([]string, len(values))
				for i, value := range values {
					arns[i] = value.(string)
				}
				return efsWritePolicy(arns)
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

	ns, err := resolveNamespace(ctx, name, args.CloudMapNamespaceId, args.CloudMapNamespaceName, network.vpcId, tags(name), child)
	if err != nil {
		return nil, err
	}

	cluster, err := resolveCluster(ctx, name, args.ClusterArn, tags(name), child)
	if err != nil {
		return nil, err
	}

	deploy := natsMemberDeployment{
		cluster: cluster, region: region, routePasswordARN: routePasswordARN, logGroup: logGroup.Name,
		ns: ns, executionRole: executionRole, taskRole: taskRole, roleWaits: roleWaits,
		net: network, taskGroups: pulumi.StringArray{taskGroup},
		waits: append(network.egress(), groupRules...),
	}
	if s.replicas > 1 {
		routeGroup, wait, err := newNatsRouteGroup(ctx, name, network.vpcId, tags(name), pulumi.Parent(comp))
		if err != nil {
			return nil, err
		}
		deploy.taskGroups = append(deploy.taskGroups, routeGroup)
		deploy.waits = append(deploy.waits, wait...)
	}
	frontDoor, err := newNatsWebsocket(ctx, name, args.Websocket, members, network, region, tags(name), pulumi.Parent(comp))
	if err != nil {
		return nil, err
	}
	if frontDoor != nil {
		deploy.taskGroups = append(deploy.taskGroups, frontDoor.originGroup)
		deploy.waits = append(deploy.waits, frontDoor.waits...)
		deploy.targetGroups = frontDoor.targetGroups
	}
	if err := deploy.deployMembers(ctx, s, args, members, tags, child, pulumi.Parent(comp)); err != nil {
		return nil, err
	}

	alarmTopic, err := newNatsAlarms(ctx, comp, name, args, s, cluster, region, logGroup.Name, members, tags(name), child)
	if err != nil {
		return nil, err
	}
	primary := members[0]
	comp.ServiceArn = primary.service.ID().ToStringOutput()
	comp.ServiceName = primary.service.Name
	comp.EfsId = primary.data.fileSystem.ID().ToStringOutput()
	comp.LogGroupName = logGroup.Name
	comp.TaskDefinitionArn = primary.task.Arn
	comp.InternalUrl = primary.clientURL
	comp.NatsReplicas = pulumi.Int(s.replicas).ToIntOutput()
	serverNames, err := s.serverNames(args)
	if err != nil {
		return nil, err
	}
	comp.ServerNames = serverNames.ToStringArrayOutput()
	comp.AlarmTopicArn = alarmTopic
	comp.WebsocketUrl = pulumi.String("").ToStringOutput()
	comp.WebsocketDnsName = pulumi.String("").ToStringOutput()
	if frontDoor != nil {
		comp.WebsocketUrl = pulumi.String("wss://" + args.Websocket.Hostname + "/").ToStringOutput()
		comp.WebsocketDnsName = frontDoor.dnsName
	}
	comp.InternalUrls, err = provisionNatsTopology(ctx, name, args, s, deploy, members, logGroup, taskGroup, roles, tags(name), pulumi.Parent(comp))
	if err != nil {
		return nil, err
	}
	comp.MetricNamespace = pulumi.String(s.metricNamespace).ToStringOutput()
	comp.VpcId, comp.SubnetIds = network.exported()
	comp.SecurityGroupId = taskGroup
	comp.ClusterArn = cluster
	comp.CloudMapNamespaceId, comp.CloudMapNamespaceName = ns.id, ns.name
	comp.ExecutionRoleArn, comp.TaskRoleArn = executionRole, taskRole
	return comp, nil
}

type natsSettings struct {
	launch                                                         rendering.Launch
	cloudMapServiceName, cloudMapLogicalName, family, logGroupName string
	filterPrefix, cpu, memory, platformVersion, metricNamespace    string
	logRetentionDays                                               int
	replicas, maxFileStoreGb                                       int
	goMemoryLimit                                                  string
}

func (args *NatsServiceArgs) resolve(name string) (natsSettings, error) {
	launch, err := args.validate()
	if err != nil {
		return natsSettings{}, err
	}
	if err := checkRoleNames(name, madeRoles(args.ExecutionRoleArn == nil, args.TaskRoleArn == nil), args.NamePrefix); err != nil {
		return natsSettings{}, err
	}
	if args.Topology != nil {
		if err := checkRoleNames(name, []string{"-topology-execution-role"}, args.NamePrefix); err != nil {
			return natsSettings{}, err
		}
	}
	if err := checkCloudMapNames(name, args.CloudMapServiceName != "", args.CloudMapNamespaceId == nil); err != nil {
		return natsSettings{}, err
	}
	replicas, storeGb, memory, goLimit, err := resolveNatsCapacity(args, name)
	if err != nil {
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
		memory:              memory,
		replicas:            replicas,
		maxFileStoreGb:      storeGb,
		goMemoryLimit:       goLimit,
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
	authorization, err := args.Authorization.Core()
	if err != nil {
		return rendering.Launch{}, err
	}
	configPath := ""
	if args.Authorization != nil {
		configPath = *args.ConfigPath
	}
	launch, err := rendering.NatsLaunch(authorization, args.ConfigHeader, args.ServerArgs, configPath)
	if err != nil {
		return rendering.Launch{}, err
	}
	if a := args.Authorization; a != nil && a.Callout != nil && a.NoAuthUser != "" {
		return rendering.Launch{}, core.InputErrorf("authorization.noAuthUser", "authorization.noAuthUser %q beside authorization.callout lets in a client that presents no credential, and the auth service never sees it: remove noAuthUser, and give each client that uses it a credential", a.NoAuthUser)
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
	if err := checkRoleSettings(args.ExecutionRoleArn == nil || args.TaskRoleArn == nil || args.Topology != nil, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return rendering.Launch{}, err
	}
	if err := refuseServiceTag(args.BaseTags); err != nil {
		return rendering.Launch{}, err
	}
	if err := args.validateMemberInputs(launch); err != nil {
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
	protect          bool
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
	storeOpts := child
	if shape.protect {
		storeOpts = append(slices.Clip(child), pulumi.Protect(true), pulumi.RetainOnDelete(true))
	}
	fs, err := efs.NewFileSystem(ctx, prefix, &efs.FileSystemArgs{
		Encrypted:       pulumi.Bool(true),
		PerformanceMode: pulumi.String("generalPurpose"),
		ThroughputMode:  pulumi.String("elastic"),
		Tags:            tags,
	}, storeOpts...)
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
	}, storeOpts...)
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
