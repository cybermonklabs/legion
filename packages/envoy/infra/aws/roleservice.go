package aws

import (
	"cmp"
	"fmt"
	"slices"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

const roleServiceType = "envoy-infra:aws:RoleService"

type RoleServiceArgs struct {
	Image        string                  `pulumi:"image"`
	NatsUrls     pulumi.StringArrayInput `pulumi:"natsUrls"`
	NatsAudience string                  `pulumi:"natsAudience"`

	BrokerReleaseImage    pulumi.StringInput `pulumi:"brokerReleaseImage"`
	BrokerServiceRevision pulumi.StringInput `pulumi:"brokerServiceRevision"`
	HubServiceRevision    pulumi.StringInput `pulumi:"hubServiceRevision"`
	HubAuthConfig         pulumi.StringInput `pulumi:"hubAuthConfig"`

	ProjectAccessMode            *string                              `pulumi:"projectAccessMode,optional"`
	ProjectAccessUrl             pulumi.StringInput                   `pulumi:"projectAccessUrl,optional"`
	ProjectAccessAudience        *string                              `pulumi:"projectAccessAudience,optional"`
	ProjectAccessSecurityGroupId pulumi.StringInput                   `pulumi:"projectAccessSecurityGroupId,optional"`
	ProjectAccessTailnet         *RoleServiceProjectAccessTailnetArgs `pulumi:"projectAccessTailnet,optional"`
	Cpu                          string                               `pulumi:"cpu,optional"`
	Memory                       string                               `pulumi:"memory,optional"`

	TaskRoleArn              pulumi.StringInput `pulumi:"taskRoleArn"`
	ProvisionTaskRoleArn     pulumi.StringInput `pulumi:"provisionTaskRoleArn"`
	AuthorityEndpoint        pulumi.StringInput `pulumi:"authorityEndpoint"`
	AuthorityResourceId      pulumi.StringInput `pulumi:"authorityResourceId"`
	AuthoritySecurityGroupId pulumi.StringInput `pulumi:"authoritySecurityGroupId"`
	HubFileSystemId          pulumi.StringInput `pulumi:"hubFileSystemId"`
	BucketsSeedSecretArn     pulumi.StringInput `pulumi:"bucketsSeedSecretArn"`

	ClusterArn      pulumi.StringInput   `pulumi:"clusterArn"`
	SubnetIds       []pulumi.StringInput `pulumi:"subnetIds"`
	SecurityGroupId pulumi.StringInput   `pulumi:"securityGroupId"`
	Region          string               `pulumi:"region,optional"`

	PermissionsBoundaryArn pulumi.StringInput `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string             `pulumi:"iamPath,optional"`
	NamePrefix             string             `pulumi:"namePrefix,optional"`
	BaseTags               map[string]string  `pulumi:"baseTags,optional"`
	LogRetentionDays       *int               `pulumi:"logRetentionDays,optional"`
}

type RoleService struct {
	pulumi.ResourceState
	ProvisionTaskDefinitionArn pulumi.StringOutput `pulumi:"provisionTaskDefinitionArn"`
	ProvisionLogGroupName      pulumi.StringOutput `pulumi:"provisionLogGroupName"`
	NatsProvisioned            pulumi.StringOutput `pulumi:"natsProvisioned"`
	TaskDefinitionArn          pulumi.StringOutput `pulumi:"taskDefinitionArn"`
	ServiceArn                 pulumi.StringOutput `pulumi:"serviceArn"`
	LogGroupName               pulumi.StringOutput `pulumi:"logGroupName"`
}

func (args *RoleServiceArgs) validate(name string) error {
	if err := seededPlainInput(*args); err != nil {
		return err
	}
	if !dispatchImageShape.MatchString(args.Image) {
		return core.InputErrorf("image", "image %q is not an image by digest, <repository>@sha256:<64 hex>: the provisioning job and role service run the Envoy image's envoy-infra, envoy-role-service and envoy-identity", args.Image)
	}
	if err := rendering.CheckNatsAudience("natsAudience", args.NatsAudience); err != nil {
		return err
	}
	if _, err := args.publicProjectAccess(); err != nil {
		return err
	}
	for _, in := range []struct {
		input string
		set   bool
	}{
		{"natsUrls", args.NatsUrls != nil}, {"provisionTaskRoleArn", args.ProvisionTaskRoleArn != nil},
		{"taskRoleArn", args.TaskRoleArn != nil},
		{"authorityEndpoint", args.AuthorityEndpoint != nil}, {"authorityResourceId", args.AuthorityResourceId != nil},
		{"authoritySecurityGroupId", args.AuthoritySecurityGroupId != nil},
		{"hubFileSystemId", args.HubFileSystemId != nil}, {"clusterArn", args.ClusterArn != nil},
		{"bucketsSeedSecretArn", args.BucketsSeedSecretArn != nil},
		{"brokerReleaseImage", args.BrokerReleaseImage != nil}, {"brokerServiceRevision", args.BrokerServiceRevision != nil},
		{"hubServiceRevision", args.HubServiceRevision != nil}, {"hubAuthConfig", args.HubAuthConfig != nil},
		{"securityGroupId", args.SecurityGroupId != nil}, {"subnetIds", len(args.SubnetIds) > 0},
	} {
		if !in.set {
			return core.InputErrorf(in.input, "%s is required: the provisioning job runs in your cluster and network, as its own task role, against the hub and the authority", in.input)
		}
	}
	if runtime, ok := args.TaskRoleArn.(pulumi.String); ok {
		if provision, ok := args.ProvisionTaskRoleArn.(pulumi.String); ok && runtime == provision {
			return core.InputErrorf("taskRoleArn", "taskRoleArn must differ from provisionTaskRoleArn: the runtime cannot use the provisioner's credentials")
		}
	}
	if broker, ok := args.BrokerReleaseImage.(pulumi.String); ok && string(broker) != args.Image {
		return core.InputErrorf("brokerReleaseImage", "brokerReleaseImage must match image: the broker and provisioning task must run one release")
	}
	if err := checkRoleSettings(true, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return err
	}
	for _, roleName := range []string{name, name + "-provision"} {
		if err := checkRoleNames(roleName, madeRoles(true, false), args.NamePrefix); err != nil {
			return err
		}
	}
	return refuseServiceTag(args.BaseTags)
}

// NewRoleService provisions the hub and authority before starting the production runtime with its own task role.
// NatsProvisioned depends only on provisioning, so the hub's other clients can depend on it without a runtime cycle.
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
	args = &checked

	comp := &RoleService{}
	if err := ctx.RegisterComponentResource(roleServiceType, name, comp, opts...); err != nil {
		return nil, err
	}
	child := childOptions(comp, false)
	invoke := pulumi.Parent(comp)
	tags := serviceTags(args.BaseTags, name+"-provision")
	region := resolveRegion(ctx, args.Region, invoke)
	account := awssdk.GetCallerIdentityOutput(ctx, awssdk.GetCallerIdentityOutputArgs{}, invoke).AccountId()

	execution, policies, err := newTaskRole(ctx, name+"-provision-execution-role", roleSettings{
		boundary: args.PermissionsBoundaryArn, path: args.IamPath, namePrefix: args.NamePrefix,
	}, []string{ecsTaskExecutionPolicy}, tags, child)
	if err != nil {
		return nil, err
	}
	seedRead, err := newInlinePolicy(ctx, name+"-provision-execution-buckets-seed-read", execution.Name,
		args.BucketsSeedSecretArn.ToStringOutput().ApplyT(func(arn string) string { return secretReadPolicy(arn) }).(pulumi.StringOutput), child)
	if err != nil {
		return nil, err
	}
	taskRoleName := args.ProvisionTaskRoleArn.ToStringOutput().ApplyT(roleNameOf).(pulumi.StringOutput)
	identity, err := newInlinePolicy(ctx, name+"-provision-sts-identity-token", taskRoleName, pulumi.String(identityTokenPolicy(args.NatsAudience)), child)
	if err != nil {
		return nil, err
	}
	connect, err := newInlinePolicy(ctx, name+"-provision-database-connect", taskRoleName,
		pulumi.All(account, region, args.AuthorityResourceId).ApplyT(func(v []any) string {
			return policyDocument(allow("rds-db:connect",
				"arn:aws:rds-db:"+v[1].(string)+":"+v[0].(string)+":dbuser:"+v[2].(string)+"/"+rendering.AuthorityProvisionUser))
		}).(pulumi.StringOutput), child)
	if err != nil {
		return nil, err
	}
	logs, err := newLogGroup(ctx, name+"-provision-log-group", "/ecs/"+args.NamePrefix+name+"-provision",
		orInt(args.LogRetentionDays, defaultLogRetentionDays), tags, child)
	if err != nil {
		return nil, err
	}
	release := pulumi.All(args.BrokerReleaseImage, args.BrokerServiceRevision, args.HubServiceRevision, args.HubAuthConfig).ApplyT(func(v []any) (string, error) {
		if err := checkRoleServiceRelease(args.Image, v[0].(string), v[1].(string), v[2].(string), v[3].(string)); err != nil {
			return "", err
		}
		return v[0].(string), nil
	}).(pulumi.StringOutput)
	definitions := pulumi.All(args.NatsUrls.ToStringArrayOutput(), args.AuthorityEndpoint, logs.Name, region, args.BucketsSeedSecretArn, release, args.HubAuthConfig).ApplyT(func(v []any) string {
		return rendering.ProvisionContainerDefinitions(rendering.Provision{
			Image: v[5].(string), Audience: args.NatsAudience, NatsURLs: v[0].([]string),
			AuthorityAddress: rendering.AuthorityAddress(v[1].(string)), BucketsSeedArn: v[4].(string),
			LogGroup: v[2].(string), Region: v[3].(string), HubAuthConfig: v[6].(string),
		})
	}).(pulumi.StringOutput)
	taskArgs := fargateTask{
		family: args.NamePrefix + name + "-provision", cpu: "256", memory: "512",
		executionRoleArn: execution.Arn, taskRoleArn: args.ProvisionTaskRoleArn,
		containerDefinitions: definitions, tags: tags,
	}.args()
	taskArgs.Volumes = scratchVolumes(rendering.NatsTokenVolume)
	task, err := ecs.NewTaskDefinition(ctx, name+"-provision-task", taskArgs,
		append(slices.Clip(child), pulumi.DependsOn(append(policies, identity, connect, seedRead)))...)
	if err != nil {
		return nil, err
	}
	authority, err := newPeerRules(ctx, name+"-provision", args.SecurityGroupId, "authority", args.AuthoritySecurityGroupId, 5432, "", child)
	if err != nil {
		return nil, err
	}
	run, err := newRunOnce(ctx, name+"-provision", onceTaskPlace{
		cluster: args.ClusterArn.ToStringOutput(), securityGroup: args.SecurityGroupId.ToStringOutput(), region: region,
		subnets: pulumi.StringArray(args.SubnetIds).ToStringArrayOutput(),
	}, task, logs, onceTask{
		containerName: rendering.ProvisionContainerName, exitContainer: rendering.ProvisionContainerName,
		otherContainers: []string{rendering.NatsTokenWriterName}, waitMinutes: 40,
	}, "40m", pulumi.Array{task.Arn, args.HubFileSystemId, args.AuthorityEndpoint, release, args.BrokerServiceRevision, args.HubServiceRevision},
		append(slices.Clip(child), pulumi.DependsOn(append([]pulumi.Resource{task}, authority...)))...)
	if err != nil {
		return nil, err
	}
	runtimeTags := serviceTags(args.BaseTags, name)
	runtimeExecution, runtimePolicies, err := newTaskRole(ctx, name+"-execution-role", roleSettings{
		boundary: args.PermissionsBoundaryArn, path: args.IamPath, namePrefix: args.NamePrefix,
	}, []string{ecsTaskExecutionPolicy}, runtimeTags, child)
	if err != nil {
		return nil, err
	}
	runtimeRole := pulumi.All(args.TaskRoleArn, args.ProvisionTaskRoleArn).ApplyT(func(v []any) (string, error) {
		arn := v[0].(string)
		if arn == v[1].(string) {
			return "", core.InputErrorf("taskRoleArn", "taskRoleArn must differ from provisionTaskRoleArn: the runtime cannot use the provisioner's credentials")
		}
		return arn, nil
	}).(pulumi.StringOutput)
	runtimeRoleName := runtimeRole.ApplyT(roleNameOf).(pulumi.StringOutput)
	runtimeIdentity, err := newInlinePolicy(ctx, name+"-sts-identity-token", runtimeRoleName, pulumi.String(identityTokenPolicy(args.NatsAudience)), child)
	if err != nil {
		return nil, err
	}
	public, _ := args.publicProjectAccess()
	runtimePolicies = append(runtimePolicies, runtimeIdentity)
	var projectAccessRules []pulumi.Resource
	if public {
		identity, err := newInlinePolicy(ctx, name+"-dispatch-sts-identity-token", runtimeRoleName,
			pulumi.String(identityTokenPolicy(*args.ProjectAccessAudience)), child)
		if err != nil {
			return nil, err
		}
		runtimePolicies = append(runtimePolicies, identity)
		if t := args.ProjectAccessTailnet; t != nil {
			read, err := newInlinePolicy(ctx, name+"-execution-project-access-oauth-read", runtimeExecution.Name,
				t.ClientSecretArn.ToStringOutput().ApplyT(func(arn string) string { return secretReadPolicy(arn) }).(pulumi.StringOutput), child)
			if err != nil {
				return nil, err
			}
			runtimePolicies = append(runtimePolicies, read)
		}
		if group := args.ProjectAccessSecurityGroupId; group != nil {
			for _, rule := range []struct {
				suffix, direction string
				group, source     pulumi.StringInput
			}{
				{"project-access-ingress-task", "ingress", group, args.SecurityGroupId},
				{"task-egress-project-access", "egress", args.SecurityGroupId, group},
			} {
				made, err := newGroupRule(ctx, name+"-"+rule.suffix, rule.direction, rule.group, rule.source, 443, child)
				if err != nil {
					return nil, err
				}
				projectAccessRules = append(projectAccessRules, made)
			}
		}
	}
	runtimeConnect, err := newInlinePolicy(ctx, name+"-database-connect", runtimeRoleName,
		pulumi.All(account, region, args.AuthorityResourceId).ApplyT(func(v []any) string {
			return policyDocument(allow("rds-db:connect",
				"arn:aws:rds-db:"+v[1].(string)+":"+v[0].(string)+":dbuser:"+v[2].(string)+"/"+rendering.AuthorityServiceUser))
		}).(pulumi.StringOutput), child)
	if err != nil {
		return nil, err
	}
	runtimeLogs, err := newLogGroup(ctx, name+"-log-group", "/ecs/"+args.NamePrefix+name,
		orInt(args.LogRetentionDays, defaultLogRetentionDays), runtimeTags, child)
	if err != nil {
		return nil, err
	}
	runtimeDefinitions := pulumi.All(args.NatsUrls.ToStringArrayOutput(), args.AuthorityEndpoint, runtimeLogs.Name, region,
		args.projectAccessInputs().ToStringMapOutput()).ApplyT(func(v []any) (string, error) {
		return rendering.RoleServiceContainerDefinitions(rendering.RoleService{
			Image: args.Image, Audience: args.NatsAudience, NatsURLs: v[0].([]string),
			AuthorityAddress: rendering.AuthorityServiceAddress(v[1].(string)),
			LogGroup:         v[2].(string), Region: v[3].(string),
			ProjectAccess: args.resolvedProjectAccess(v[4].(map[string]string)),
		})
	}).(pulumi.StringOutput)
	cpu, memory := "256", "512"
	if public {
		cpu, memory = "512", "1024"
		if args.ProjectAccessTailnet != nil {
			cpu, memory = "1024", "2048"
		}
	}
	runtimeArgs := fargateTask{
		family: args.NamePrefix + name, cpu: cmp.Or(args.Cpu, cpu), memory: cmp.Or(args.Memory, memory),
		executionRoleArn: runtimeExecution.Arn, taskRoleArn: runtimeRole,
		containerDefinitions: runtimeDefinitions, tags: runtimeTags,
	}.args()
	runtimeVolumes := scratchVolumes(rendering.NatsTokenVolume)
	if public {
		runtimeVolumes = append(runtimeVolumes, scratchVolumes(rendering.DispatchTokenVolume)...)
	}
	runtimeArgs.Volumes = runtimeVolumes
	runtimeTask, err := ecs.NewTaskDefinition(ctx, name+"-task", runtimeArgs,
		append(slices.Clip(child), pulumi.DependsOn(append(runtimePolicies, runtimeConnect)))...)
	if err != nil {
		return nil, err
	}
	runtimeWaits := append([]pulumi.Resource{runtimeTask, run}, authority...)
	runtimeWaits = append(runtimeWaits, projectAccessRules...)
	service, err := ecs.NewService(ctx, name+"-service", &ecs.ServiceArgs{
		Cluster: args.ClusterArn, TaskDefinition: runtimeTask.Arn, DesiredCount: pulumi.Int(1),
		LaunchType: pulumi.String("FARGATE"), AvailabilityZoneRebalancing: pulumi.String("DISABLED"),
		DeploymentMaximumPercent: pulumi.Int(200), DeploymentMinimumHealthyPercent: pulumi.Int(100),
		DeploymentCircuitBreaker: ecs.ServiceDeploymentCircuitBreakerArgs{Enable: pulumi.Bool(true), Rollback: pulumi.Bool(true)},
		WaitForSteadyState:       pulumi.Bool(true),
		NetworkConfiguration: ecs.ServiceNetworkConfigurationArgs{
			Subnets: pulumi.StringArray(args.SubnetIds), SecurityGroups: pulumi.StringArray{args.SecurityGroupId},
			AssignPublicIp: pulumi.Bool(false),
		},
		Tags: runtimeTags,
	}, append(slices.Clip(child),
		pulumi.DependsOn(runtimeWaits),
		pulumi.Timeouts(&pulumi.CustomTimeouts{Create: "15m", Update: "15m"}))...)
	if err != nil {
		return nil, err
	}
	comp.TaskDefinitionArn, comp.ServiceArn, comp.LogGroupName = runtimeTask.Arn, service.ID().ToStringOutput(), runtimeLogs.Name
	comp.ProvisionTaskDefinitionArn = task.Arn
	comp.ProvisionLogGroupName = logs.Name
	comp.NatsProvisioned = pulumi.All(run.ID(), task.Arn).ApplyT(func(v []any) string { return v[1].(string) }).(pulumi.StringOutput)
	return comp, nil
}
