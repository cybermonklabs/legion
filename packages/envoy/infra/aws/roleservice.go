package aws

import (
	"fmt"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

const roleServiceType = "envoy-infra:aws:RoleService"

type RoleServiceArgs struct {
	Image            string                  `pulumi:"image"`
	NatsUrls         pulumi.StringArrayInput `pulumi:"natsUrls"`
	NatsAudience     string                  `pulumi:"natsAudience"`
	NatsServiceNames pulumi.StringArrayInput `pulumi:"natsServiceNames"`
	TaskRoleArn      pulumi.StringInput      `pulumi:"taskRoleArn"`

	HubServiceArn        pulumi.StringInput `pulumi:"hubServiceArn"`
	HubFileSystemId      pulumi.StringInput `pulumi:"hubFileSystemId"`
	BrokerServiceName    pulumi.StringInput `pulumi:"brokerServiceName"`
	BucketsSeedSecretArn pulumi.StringInput `pulumi:"bucketsSeedSecretArn"`

	ClusterArn      pulumi.StringInput      `pulumi:"clusterArn"`
	SubnetIds       pulumi.StringArrayInput `pulumi:"subnetIds"`
	SecurityGroupId pulumi.StringInput      `pulumi:"securityGroupId"`
	Region          string                  `pulumi:"region,optional"`

	PermissionsBoundaryArn pulumi.StringInput `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string             `pulumi:"iamPath,optional"`
	NamePrefix             string             `pulumi:"namePrefix,optional"`
	BaseTags               map[string]string  `pulumi:"baseTags,optional"`
	LogRetentionDays       *int               `pulumi:"logRetentionDays,optional"`
}

type RoleService struct {
	pulumi.ResourceState
	ServiceArn                 pulumi.StringOutput `pulumi:"serviceArn"`
	TaskDefinitionArn          pulumi.StringOutput `pulumi:"taskDefinitionArn"`
	LogGroupName               pulumi.StringOutput `pulumi:"logGroupName"`
	ProvisionTaskDefinitionArn pulumi.StringOutput `pulumi:"provisionTaskDefinitionArn"`
	ProvisionLogGroupName      pulumi.StringOutput `pulumi:"provisionLogGroupName"`
	NatsProvisioned            pulumi.StringOutput `pulumi:"natsProvisioned"`
}

func (args *RoleServiceArgs) validate(name string) error {
	if err := seededPlainInput(*args); err != nil {
		return err
	}
	if !dispatchImageShape.MatchString(args.Image) {
		return core.InputErrorf("image", "image %q is not an image by digest, <repository>@sha256:<64 hex>: the tasks run the Envoy image's envoy-role-service, envoy-identity and envoy-infra", args.Image)
	}
	if err := rendering.CheckNatsAudience("natsAudience", args.NatsAudience); err != nil {
		return err
	}
	for _, in := range []struct {
		input string
		set   bool
	}{
		{"natsUrls", args.NatsUrls != nil}, {"natsServiceNames", args.NatsServiceNames != nil}, {"taskRoleArn", args.TaskRoleArn != nil},
		{"hubServiceArn", args.HubServiceArn != nil}, {"hubFileSystemId", args.HubFileSystemId != nil},
		{"brokerServiceName", args.BrokerServiceName != nil}, {"bucketsSeedSecretArn", args.BucketsSeedSecretArn != nil},
		{"clusterArn", args.ClusterArn != nil}, {"securityGroupId", args.SecurityGroupId != nil}, {"subnetIds", args.SubnetIds != nil},
	} {
		if !in.set {
			return core.InputErrorf(in.input, "%s is required: the role service and the provisioning job run in your cluster and network, once your hub and its auth service serve", in.input)
		}
	}
	if err := checkRoleSettings(true, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return err
	}
	if err := checkRoleNames(name+provisionSuffix, madeRoles(true, false), args.NamePrefix); err != nil {
		return err
	}
	return refuseServiceTag(args.BaseTags)
}

const provisionSuffix = "-provision"

type roleServiceBuild struct {
	ctx    *pulumi.Context
	name   string
	args   *RoleServiceArgs
	region pulumi.StringOutput
	child  []pulumi.ResourceOption
}

// NewRoleService registers the role service's component: the provisioning job, a run-once task that makes the buckets
// the hub's clients open, and the role service, which signs in through the auth callout as the task role it is given.
// The job runs once the hub and the auth service are steady, and again when its task definition or the hub's file
// system changes. The role service starts after it, and natsProvisioned lets the listener and Dispatch do the same.
func NewRoleService(ctx *pulumi.Context, name string, args *RoleServiceArgs, opts ...pulumi.ResourceOption) (*RoleService, error) {
	if err := refuseSeededName(roleServiceType, name); err != nil {
		return nil, err
	}
	if err := args.validate(name); err != nil {
		return nil, fmt.Errorf("%s %s: %w", roleServiceType, name, err)
	}
	for _, pkg := range []string{"aws", "command"} {
		if err := providers.Require(ctx.Context(), roleServiceType, pkg, opts...); err != nil {
			return nil, err
		}
	}
	checked := *args
	refuseSeedInputs(&checked, roleServiceType+" "+name)

	comp := &RoleService{}
	if err := ctx.RegisterComponentResource(roleServiceType, name, comp, opts...); err != nil {
		return nil, err
	}
	b := &roleServiceBuild{ctx: ctx, name: name, args: &checked, child: childOptions(comp, false)}
	b.region = resolveRegion(ctx, args.Region, pulumi.Parent(comp))
	provisioned, err := b.provision(comp)
	if err != nil {
		return nil, err
	}
	if err := b.serve(comp, provisioned); err != nil {
		return nil, err
	}
	return comp, nil
}

func (b *roleServiceBuild) executionRole(name string, tags pulumi.StringMap) (*iam.Role, []pulumi.Resource, error) {
	return newTaskRole(b.ctx, name+"-execution-role", roleSettings{
		boundary: b.args.PermissionsBoundaryArn, path: b.args.IamPath, namePrefix: b.args.NamePrefix,
	}, []string{ecsTaskExecutionPolicy}, tags, b.child)
}

func (b *roleServiceBuild) logGroup(name string, tags pulumi.StringMap) (*cloudwatch.LogGroup, error) {
	return newLogGroup(b.ctx, name+"-log-group", "/ecs/"+b.args.NamePrefix+name, orInt(b.args.LogRetentionDays, defaultLogRetentionDays), tags, b.child)
}

func (b *roleServiceBuild) provision(comp *RoleService) (pulumi.Resource, error) {
	args, name := b.args, b.name+provisionSuffix
	tags := serviceTags(args.BaseTags, name)
	execution, waits, err := b.executionRole(name, tags)
	if err != nil {
		return nil, err
	}
	seedRead, err := newInlinePolicy(b.ctx, name+"-execution-buckets-seed-read", execution.Name,
		args.BucketsSeedSecretArn.ToStringOutput().ApplyT(func(arn string) string { return secretReadPolicy(arn) }).(pulumi.StringOutput), b.child)
	if err != nil {
		return nil, err
	}
	logs, err := b.logGroup(name, tags)
	if err != nil {
		return nil, err
	}
	task, err := ecs.NewTaskDefinition(b.ctx, name+"-task", fargateTask{
		family: args.NamePrefix + name, cpu: "256", memory: "512", executionRoleArn: execution.Arn, tags: tags,
		containerDefinitions: pulumi.All(args.NatsUrls.ToStringArrayOutput(), args.BucketsSeedSecretArn, logs.Name, b.region).ApplyT(func(v []any) string {
			return rendering.ProvisionContainerDefinitions(rendering.Provision{
				Image: args.Image, NatsURLs: v[0].([]string), BucketsSeedArn: v[1].(string), LogGroup: v[2].(string), Region: v[3].(string),
			})
		}).(pulumi.StringOutput),
	}.args(), withOpts(b.child, pulumi.DependsOn(append(waits, seedRead)))...)
	if err != nil {
		return nil, err
	}
	store := pulumi.All(args.HubFileSystemId, args.HubServiceArn, args.BrokerServiceName).ApplyT(func(v []any) string { return v[0].(string) }).(pulumi.StringOutput)
	run, err := newRunOnce(b.ctx, name, onceTaskPlace{
		cluster: args.ClusterArn.ToStringOutput(), securityGroup: args.SecurityGroupId.ToStringOutput(), region: b.region,
		subnets: args.SubnetIds.ToStringArrayOutput(),
	}, task, logs, onceTask{containerName: rendering.ProvisionContainerName}, "15m", pulumi.Array{task.Arn, store},
		withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{task}))...)
	if err != nil {
		return nil, err
	}
	comp.ProvisionTaskDefinitionArn, comp.ProvisionLogGroupName = task.Arn, logs.Name
	comp.NatsProvisioned = pulumi.All(run.ID(), task.Arn).ApplyT(func(v []any) string { return v[1].(string) }).(pulumi.StringOutput)
	return run, nil
}

func (b *roleServiceBuild) serve(comp *RoleService, provisioned pulumi.Resource) error {
	args, name := b.args, b.name
	tags := serviceTags(args.BaseTags, name)
	execution, waits, err := b.executionRole(name, tags)
	if err != nil {
		return err
	}
	identity, err := newInlinePolicy(b.ctx, name+"-sts-identity-token", args.TaskRoleArn.ToStringOutput().ApplyT(roleNameOf).(pulumi.StringOutput),
		pulumi.String(identityTokenPolicy(args.NatsAudience)), b.child)
	if err != nil {
		return err
	}
	logs, err := b.logGroup(name, tags)
	if err != nil {
		return err
	}
	taskArgs := fargateTask{
		family: args.NamePrefix + name, cpu: "256", memory: "512", executionRoleArn: execution.Arn, taskRoleArn: args.TaskRoleArn, tags: tags,
		containerDefinitions: pulumi.All(args.NatsUrls.ToStringArrayOutput(), logs.Name, b.region, args.NatsServiceNames.ToStringArrayOutput()).ApplyT(func(v []any) (string, error) {
			return rendering.RoleServiceContainerDefinitions(rendering.RoleService{
				Image: args.Image, Audience: args.NatsAudience, NatsURLs: v[0].([]string), Dispatches: rendering.DispatchesOf(v[3].([]string)),
				LogGroup: v[1].(string), Region: v[2].(string),
			})
		}).(pulumi.StringOutput),
	}.args()
	taskArgs.Volumes = scratchVolumes(rendering.NatsTokenVolume)
	task, err := ecs.NewTaskDefinition(b.ctx, name+"-task", taskArgs, withOpts(b.child, pulumi.DependsOn(append(waits, identity)))...)
	if err != nil {
		return err
	}
	service, err := ecs.NewService(b.ctx, name+"-service", &ecs.ServiceArgs{
		Cluster: args.ClusterArn, TaskDefinition: task.Arn, DesiredCount: pulumi.Int(1), LaunchType: pulumi.String("FARGATE"),
		AvailabilityZoneRebalancing:     pulumi.String("DISABLED"),
		DeploymentMinimumHealthyPercent: pulumi.Int(100), DeploymentMaximumPercent: pulumi.Int(200),
		DeploymentCircuitBreaker: ecs.ServiceDeploymentCircuitBreakerArgs{Enable: pulumi.Bool(true), Rollback: pulumi.Bool(true)},
		WaitForSteadyState:       pulumi.Bool(true),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: args.SubnetIds, SecurityGroups: pulumi.StringArray{args.SecurityGroupId}, AssignPublicIp: pulumi.Bool(false),
		},
		Tags: tags,
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{provisioned}), pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "15m", Update: "15m"}))...)
	if err != nil {
		return err
	}
	comp.ServiceArn, comp.TaskDefinitionArn, comp.LogGroupName = service.ID().ToStringOutput(), task.Arn, logs.Name
	return nil
}
