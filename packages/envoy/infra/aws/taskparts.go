package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

type namedRole struct {
	physical, path, service string
	tags                    pulumi.StringMap
	boundary, trust         pulumi.StringInput
}

func newNamedRole(ctx *pulumi.Context, logical string, r namedRole, child []pulumi.ResourceOption) (*iam.Role, error) {
	args := &iam.RoleArgs{
		Name: pulumi.String(r.physical), AssumeRolePolicy: pulumi.String(trustPolicy(r.service)), Tags: r.tags,
	}
	if r.trust != nil {
		args.AssumeRolePolicy = r.trust
	}
	if r.path != "" {
		args.Path = pulumi.String(r.path)
	}
	if r.boundary != nil {
		args.PermissionsBoundary = r.boundary
	}
	return iam.NewRole(ctx, logical, args, child...)
}

func attachTaskExecutionPolicy(ctx *pulumi.Context, logical string, role *iam.Role, child []pulumi.ResourceOption) (*iam.RolePolicyAttachment, error) {
	return iam.NewRolePolicyAttachment(ctx, logical, &iam.RolePolicyAttachmentArgs{
		Role: role.Name, PolicyArn: pulumi.String(ecsTaskExecutionPolicy),
	}, child...)
}

func newGroupRule(ctx *pulumi.Context, logical, direction string, group, source pulumi.StringInput, port int,
	child []pulumi.ResourceOption,
) (pulumi.Resource, error) {
	return ec2.NewSecurityGroupRule(ctx, logical, &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String(direction), SecurityGroupId: group, SourceSecurityGroupId: source,
		FromPort: pulumi.Int(port), ToPort: pulumi.Int(port), Protocol: pulumi.String("tcp"),
	}, child...)
}

func newPeerRules(ctx *pulumi.Context, name string, taskGroup pulumi.StringInput, key string, peer pulumi.StringInput, port int,
	ingressName string, child []pulumi.ResourceOption,
) ([]pulumi.Resource, error) {
	if ingressName == "" {
		ingressName = name + "-" + key + "-ingress-task"
	}
	ingress, err := newGroupRule(ctx, ingressName, "ingress", peer, taskGroup, port, child)
	if err != nil {
		return nil, err
	}
	if port == 443 {
		return []pulumi.Resource{ingress}, nil
	}
	egress, err := newGroupRule(ctx, name+"-task-egress-"+key, "egress", taskGroup, peer, port, child)
	if err != nil {
		return nil, err
	}
	return []pulumi.Resource{ingress, egress}, nil
}

func afterPolicies(policies pulumi.StringArrayInput) pulumi.ResourceOption {
	if policies == nil {
		return pulumi.DependsOn(nil)
	}
	return pulumi.DependsOnInputs(policies.ToStringArrayOutput().ApplyT(func([]string) []pulumi.Resource { return nil }).(pulumi.ResourceArrayOutput))
}

type tailnetNodeState struct {
	fs    *fileSystem
	write pulumi.Resource
}

func newTailnetNodeState(ctx *pulumi.Context, name string, tags func(string) pulumi.StringMap, place filesystemPlace,
	taskRole pulumi.StringInput, child []pulumi.ResourceOption,
) (*tailnetNodeState, error) {
	fs, err := newFileSystem(ctx, name, "tsnet-efs", tags("-tsnet"), place, child, fileSystemShape{
		groupDescription: "EFS mount targets for " + name + " tsnet state",
		groupTags:        tags("-tsnet-efs"),
		ruleNames:        [2]string{name + "-tsnet-efs-ingress", name + "-tsnet-nfs-egress"},
		owner:            0,
		root:             "/tsnet-state",
		permissions:      "700",
		accessPointTags:  tags("-tsnet-ap"),
	})
	if err != nil {
		return nil, err
	}
	write, err := newInlinePolicy(ctx, name+"-task-tsnet-efs-write", taskRole,
		fs.fileSystem.Arn.ApplyT(func(arn string) string { return efsWritePolicy([]string{arn}) }).(pulumi.StringOutput), child)
	if err != nil {
		return nil, err
	}
	return &tailnetNodeState{fs: fs, write: write}, nil
}

func (t *tailnetNodeState) volume() ecs.TaskDefinitionVolumeArgs {
	return t.fs.volume(rendering.TailnetStateVolume)
}

func (t *tailnetNodeState) oneTaskAtATime(service *ecs.ServiceArgs) []pulumi.Resource {
	service.DeploymentMaximumPercent = pulumi.Int(100)
	service.DeploymentMinimumHealthyPercent = pulumi.Int(0)
	return t.fs.ready()
}
