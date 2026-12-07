package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// The pieces aws:Dispatch and aws:SecretsBroker register alike: a named role, the ECS task
// execution policy on it, an inline policy, an /ecs/ log group, the rules between two security
// groups, and the ordering after the operator's kept secret policies.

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
func newGroupRule(ctx *pulumi.Context, logical, direction string, group, source pulumi.StringInput, port int, child []pulumi.ResourceOption) error {
	_, err := ec2.NewSecurityGroupRule(ctx, logical, &ec2.SecurityGroupRuleArgs{
		Type: pulumi.String(direction), SecurityGroupId: group, SourceSecurityGroupId: source,
		FromPort: pulumi.Int(port), ToPort: pulumi.Int(port), Protocol: pulumi.String("tcp"),
	}, child...)
	return err
}

// newPeerRules registers ingressName (unset: <name>-<key>-ingress-task) on peer from taskGroup, and
// <name>-task-egress-<key> to peer, except on 443, which the task's own egress already allows.
func newPeerRules(ctx *pulumi.Context, name string, taskGroup pulumi.StringInput, key string, peer pulumi.StringInput, port int,
	ingressName string, child []pulumi.ResourceOption,
) error {
	if ingressName == "" {
		ingressName = name + "-" + key + "-ingress-task"
	}
	if err := newGroupRule(ctx, ingressName, "ingress", peer, taskGroup, port, child); err != nil {
		return err
	}
	if port == 443 {
		return nil
	}
	return newGroupRule(ctx, name+"-task-egress-"+key, "egress", taskGroup, peer, port, child)
}

// afterPolicies orders a child after policies, the resource policies an operator keeps on the
// secrets it passes by ARN; none when nil.
func afterPolicies(policies pulumi.StringArrayInput) pulumi.ResourceOption {
	if policies == nil {
		return pulumi.DependsOn(nil)
	}
	return pulumi.DependsOnInputs(policies.ToStringArrayOutput().ApplyT(func([]string) []pulumi.Resource { return nil }).(pulumi.ResourceArrayOutput))
}
