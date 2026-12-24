package aws

import (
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
}

func (args *RoleServiceArgs) validate(name string) error {
	if err := seededPlainInput(*args); err != nil {
		return err
	}
	if !dispatchImageShape.MatchString(args.Image) {
		return core.InputErrorf("image", "image %q is not an image by digest, <repository>@sha256:<64 hex>: the provisioning job runs the Envoy image's envoy-infra and envoy-identity", args.Image)
	}
	if err := rendering.CheckNatsAudience("natsAudience", args.NatsAudience); err != nil {
		return err
	}
	for _, in := range []struct {
		input string
		set   bool
	}{
		{"natsUrls", args.NatsUrls != nil}, {"provisionTaskRoleArn", args.ProvisionTaskRoleArn != nil},
		{"authorityEndpoint", args.AuthorityEndpoint != nil}, {"authorityResourceId", args.AuthorityResourceId != nil},
		{"authoritySecurityGroupId", args.AuthoritySecurityGroupId != nil},
		{"hubFileSystemId", args.HubFileSystemId != nil}, {"clusterArn", args.ClusterArn != nil},
		{"bucketsSeedSecretArn", args.BucketsSeedSecretArn != nil},
		{"securityGroupId", args.SecurityGroupId != nil}, {"subnetIds", len(args.SubnetIds) > 0},
	} {
		if !in.set {
			return core.InputErrorf(in.input, "%s is required: the provisioning job runs in your cluster and network, as its own task role, against the hub and the authority", in.input)
		}
	}
	if err := checkRoleSettings(true, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return err
	}
	if err := checkRoleNames(name+"-provision", madeRoles(true, false), args.NamePrefix); err != nil {
		return err
	}
	return refuseServiceTag(args.BaseTags)
}

// NewRoleService registers the role service's component: the shared provisioning job, a run-once task as the task role
// it is given, with its own token writer, which makes the listener's copied buckets as the hub's buckets user, the
// declared stores and the generation authority, and runs again when its task definition, the hub's file system or the
// authority's endpoint changes. Only its execution role reads the buckets user's seed. The listener and Dispatch wait on
// its natsProvisioned output.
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
	definitions := pulumi.All(args.NatsUrls.ToStringArrayOutput(), args.AuthorityEndpoint, logs.Name, region, args.BucketsSeedSecretArn).ApplyT(func(v []any) string {
		return rendering.ProvisionContainerDefinitions(rendering.Provision{
			Image: args.Image, Audience: args.NatsAudience, NatsURLs: v[0].([]string),
			AuthorityAddress: rendering.AuthorityAddress(v[1].(string)), BucketsSeedArn: v[4].(string),
			LogGroup: v[2].(string), Region: v[3].(string),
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
		otherContainers: []string{rendering.NatsTokenWriterName},
	}, "20m", pulumi.Array{task.Arn, args.HubFileSystemId, args.AuthorityEndpoint},
		append(slices.Clip(child), pulumi.DependsOn(append([]pulumi.Resource{task}, authority...)))...)
	if err != nil {
		return nil, err
	}
	comp.ProvisionTaskDefinitionArn = task.Arn
	comp.ProvisionLogGroupName = logs.Name
	comp.NatsProvisioned = pulumi.All(run.ID(), task.Arn).ApplyT(func(v []any) string { return v[1].(string) }).(pulumi.StringOutput)
	return comp, nil
}
