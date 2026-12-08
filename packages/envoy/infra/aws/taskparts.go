package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// The pieces aws:Dispatch and aws:SecretsBroker register alike: a named role, the ECS task
// execution policy on it, an inline policy, an /ecs/ log group, the rules between two security
// groups, the ordering after the operator's kept secret policies, and a tailnet sidecar's node
// state.

// namedRole is a role a component names before it exists: its physical name and IAM path (none for
// the account's /), the service that assumes it, its tags and boundary (none when nil).
type namedRole struct {
	physical, path, service string
	tags                    pulumi.StringMap
	boundary                pulumi.StringInput
}

// newNamedRole registers logical, the role r.
func newNamedRole(ctx *pulumi.Context, logical string, r namedRole, child []pulumi.ResourceOption) (*iam.Role, error) {
	args := &iam.RoleArgs{
		Name: pulumi.String(r.physical), AssumeRolePolicy: pulumi.String(trustPolicy(r.service)), Tags: r.tags,
	}
	if r.path != "" {
		args.Path = pulumi.String(r.path)
	}
	if r.boundary != nil {
		args.PermissionsBoundary = r.boundary
	}
	return iam.NewRole(ctx, logical, args, child...)
}

// attachTaskExecutionPolicy registers logical, AWS's ECS task execution policy on role, by name.
func attachTaskExecutionPolicy(ctx *pulumi.Context, logical string, role *iam.Role, child []pulumi.ResourceOption) (*iam.RolePolicyAttachment, error) {
	return iam.NewRolePolicyAttachment(ctx, logical, &iam.RolePolicyAttachmentArgs{
		Role: role.Name, PolicyArn: pulumi.String(ecsTaskExecutionPolicy),
	}, child...)
}

// newEcsLogGroup registers logical, the log group /ecs/<group> kept days days.
func newEcsLogGroup(ctx *pulumi.Context, logical, group string, days int, tags pulumi.StringMap, child []pulumi.ResourceOption) (*cloudwatch.LogGroup, error) {
	return cloudwatch.NewLogGroup(ctx, logical, &cloudwatch.LogGroupArgs{
		Name: pulumi.String("/ecs/" + group), RetentionInDays: pulumi.Int(days), Tags: tags,
	}, child...)
}

// newGroupRule registers logical, a TCP rule of direction on group for port, to or from source.
func newGroupRule(ctx *pulumi.Context, logical, direction string, group, source pulumi.StringInput, port int,
	child []pulumi.ResourceOption,
) (pulumi.Resource, error) {
	return ec2.NewSecurityGroupRule(ctx, logical, &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String(direction), SecurityGroupId: group, SourceSecurityGroupId: source,
		FromPort: pulumi.Int(port), ToPort: pulumi.Int(port), Protocol: pulumi.String("tcp"),
	}, child...)
}

// newPeerRules registers ingressName (unset: <name>-<key>-ingress-task) on peer from taskGroup, and
// <name>-task-egress-<key> to peer, except on 443, which the task's own egress already allows. It
// returns the rules it registered, which a task that reaches the peer waits for.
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

// afterPolicies orders a child after policies, the resource policies an operator keeps on the
// secrets it passes by ARN; none when nil.
func afterPolicies(policies pulumi.StringArrayInput) pulumi.ResourceOption {
	if policies == nil {
		return pulumi.DependsOn(nil)
	}
	return pulumi.DependsOnInputs(policies.ToStringArrayOutput().ApplyT(func([]string) []pulumi.Resource { return nil }).(pulumi.ResourceArrayOutput))
}

// tailnetNodeState is the EFS file system a tailnet sidecar keeps its node's state on, so the node
// keeps its name, and with it its MagicDNS name, across tasks and deploys, with the task role's
// write grant: the task definition carries volume(), which tailnetSidecar mounts at
// tailnetStateDir, and waits for write; the service runs one task at a time (oneTaskAtATime).
type tailnetNodeState struct {
	fs    *fileSystem
	write pulumi.Resource
}

// newTailnetNodeState registers <name>-tsnet-efs with its group, NFS rules, one mount target per
// subnet and its access point (owned by root, which containerboot runs as), and
// <name>-task-tsnet-efs-write on taskRole. tags gives a child's tags from its service suffix.
func newTailnetNodeState(ctx *pulumi.Context, name string, tags func(string) pulumi.StringMap, place filesystemPlace,
	taskRole *iam.Role, child []pulumi.ResourceOption,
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
	write, err := newInlinePolicy(ctx, name+"-task-tsnet-efs-write", taskRole.ID(),
		fs.fileSystem.Arn.ApplyT(func(arn string) string { return efsWritePolicy([]string{arn}) }).(pulumi.StringOutput), child)
	if err != nil {
		return nil, err
	}
	return &tailnetNodeState{fs: fs, write: write}, nil
}

// volume is the task definition's tsnet-state volume, which tailnetSidecar mounts.
func (t *tailnetNodeState) volume() ecs.TaskDefinitionVolumeArgs {
	return t.fs.volume(tailnetStateVolume)
}

// oneTaskAtATime sets the service to stop its task before it starts the next, so the node the new
// task starts is the one the old task stopped being, under the same name, rather than a second node
// that takes a suffixed name; it returns what the service waits for besides: the store's mount
// targets and its NFS rules (fileSystem.ready).
func (t *tailnetNodeState) oneTaskAtATime(service *ecs.ServiceArgs) []pulumi.Resource {
	service.DeploymentMaximumPercent = pulumi.Int(100)
	service.DeploymentMinimumHealthyPercent = pulumi.Int(0)
	return t.fs.ready()
}
