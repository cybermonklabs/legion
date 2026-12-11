package aws

import (
	"slices"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/secretsmanager"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// The role names a Dispatch gives its roles, each <namePrefix><name>-<role name> under iamPath. They
// are a contract: an operator whose own resource policies name a role builds its ARN from them
// (README.md, "aws:Dispatch").
const (
	dispatchExecutionRole          = "execution-role"
	dispatchTaskRole               = "task-role"
	dispatchBootstrapExecutionRole = "bootstrap-execution-role"
	dispatchBackupExecutionRole    = "backup-execution-role"
	dispatchBackupTaskRole         = "backup-task-role"
	dispatchBackupScheduleRole     = "backup-schedule-role"
	dispatchRestoreExecutionRole   = "restore-execution-role"
	dispatchRestoreTaskRole        = "restore-task-role"
	dispatchBackfillExecutionRole  = "backfill-files-execution-role"
	dispatchBackfillTaskRole       = "backfill-files-task-role"
	dispatchAssetExecutionRole     = "asset-copy-execution-role"
	dispatchAssetTaskRole          = "asset-copy-task-role"
)

// trustPolicy lets service assume a role.
func trustPolicy(service string) string {
	return core.PyJSON(core.Object{
		{Key: "Version", Value: "2012-10-17"},
		{Key: "Statement", Value: []core.Object{{
			{Key: "Effect", Value: "Allow"},
			{Key: "Principal", Value: core.Object{{Key: "Service", Value: service}}},
			{Key: "Action", Value: "sts:AssumeRole"},
		}}},
	}, core.PyJSONOptions{EnsureASCII: true})
}

// policyDocument is an IAM policy of statements.
func policyDocument(statements ...core.Object) string {
	return core.PyJSON(core.Object{{Key: "Version", Value: "2012-10-17"}, {Key: "Statement", Value: statements}},
		core.PyJSONOptions{EnsureASCII: true})
}

// allow is an Allow statement of action (a string or a list) on resource (a string or a list).
func allow(action, resource any) core.Object {
	return core.Object{{Key: "Effect", Value: "Allow"}, {Key: "Action", Value: action}, {Key: "Resource", Value: resource}}
}

// secretReadPolicy lets a role read the secrets arn names: one ARN as a string, more as a list.
func secretReadPolicy(arns ...string) string {
	var resource any = arns
	if len(arns) == 1 {
		resource = arns[0]
	}
	return policyDocument(allow([]string{"secretsmanager:GetSecretValue"}, resource))
}

// newRole registers <name>-<role>, the role <namePrefix><name>-<role> under iamPath that
// service assumes, with boundary (none when nil).
func (b *dispatchBuild) newRole(role, service, tagService string, boundary pulumi.StringInput) (*iam.Role, error) {
	args := &iam.RoleArgs{
		Name:             pulumi.String(b.s.physical(role)),
		Path:             pulumi.String(b.s.iamPath),
		AssumeRolePolicy: pulumi.String(trustPolicy(service)),
		Tags:             b.tags(tagService),
	}
	if boundary != nil {
		args.PermissionsBoundary = boundary
	}
	return iam.NewRole(b.ctx, b.s.logical(role), args, b.child...)
}

// newTaskRole registers a role ECS tasks assume, with the component's boundary.
func (b *dispatchBuild) newTaskRole(role, tagService string) (*iam.Role, error) {
	return b.newRole(role, "ecs-tasks.amazonaws.com", tagService, b.args.PermissionsBoundaryArn)
}

// attachExecutionPolicy registers <name>-<part>, AWS's ECS task execution policy on role, by name.
func (b *dispatchBuild) attachExecutionPolicy(part string, role *iam.Role) (*iam.RolePolicyAttachment, error) {
	return iam.NewRolePolicyAttachment(b.ctx, b.s.logical(part), &iam.RolePolicyAttachmentArgs{
		Role: role.Name, PolicyArn: pulumi.String(ecsTaskExecutionPolicy),
	}, b.child...)
}

// inlinePolicy registers <name>-<part>, the inline policy document on role, by id.
func (b *dispatchBuild) inlinePolicy(part string, role *iam.Role, document pulumi.StringInput) (*iam.RolePolicy, error) {
	return newInlinePolicy(b.ctx, b.s.logical(part), role.ID(), document, b.child)
}

// secretMutations are every verb that changes a secret's value, stages, policy, lifecycle, tags
// or replication.
var secretMutations = []string{
	"secretsmanager:PutSecretValue",
	"secretsmanager:UpdateSecret",
	"secretsmanager:UpdateSecretVersionStage",
	"secretsmanager:DeleteSecret",
	"secretsmanager:RestoreSecret",
	"secretsmanager:PutResourcePolicy",
	"secretsmanager:DeleteResourcePolicy",
	"secretsmanager:RotateSecret",
	"secretsmanager:CancelRotateSecret",
	"secretsmanager:TagResource",
	"secretsmanager:UntagResource",
	"secretsmanager:ReplicateSecretToRegions",
	"secretsmanager:RemoveRegionsFromReplication",
	"secretsmanager:StopReplicationToReplica",
}

// secretResourcePolicy is a secret's resource policy: readers (aws:PrincipalArn patterns) may read
// the value and nobody else may, and only administrators may change anything about it.
func secretResourcePolicy(readers, administrators []string) string {
	everyone := core.Object{{Key: "AWS", Value: "*"}}
	denyUnless := func(sid string, action any, allowed []string) core.Object {
		return core.Object{
			{Key: "Sid", Value: sid}, {Key: "Effect", Value: "Deny"}, {Key: "Principal", Value: everyone},
			{Key: "Action", Value: action}, {Key: "Resource", Value: "*"},
			{Key: "Condition", Value: core.Object{
				{Key: "ArnNotLike", Value: core.Object{{Key: "aws:PrincipalArn", Value: allowed}}},
				{Key: "Null", Value: core.Object{{Key: "aws:PrincipalArn", Value: "false"}}},
			}},
		}
	}
	return policyDocument(
		core.Object{
			{Key: "Sid", Value: "BrokerReads"}, {Key: "Effect", Value: "Allow"}, {Key: "Principal", Value: everyone},
			{Key: "Action", Value: "secretsmanager:GetSecretValue"}, {Key: "Resource", Value: "*"},
			{Key: "Condition", Value: core.Object{{Key: "ArnLike", Value: core.Object{{Key: "aws:PrincipalArn", Value: readers}}}}},
		},
		denyUnless("DenyValueToEveryoneElse", "secretsmanager:GetSecretValue", readers),
		denyUnless("DenyMutationToNonAdministrators", secretMutations, administrators),
	)
}

// restrictSecret registers <name>-<part>-policy on secret when the operator named deployers or
// administrators, and adds it to secretPolicies: roles' ARNs and the deployers read it (Pulumi
// generates the value of each secret the component holds), and the administrators and deployers
// change it.
func (b *dispatchBuild) restrictSecret(part string, secret *secretsmanager.Secret, roles ...*iam.Role) error {
	if len(b.args.SecretDeployers) == 0 && len(b.args.SecretAdministrators) == 0 {
		return nil
	}
	arns := make([]any, len(roles))
	for i, r := range roles {
		arns[i] = r.Arn
	}
	// The administrators first, then each deployer not already among them.
	administrators := append([]string{}, b.args.SecretAdministrators...)
	for _, d := range b.args.SecretDeployers {
		if !slices.Contains(administrators, d) {
			administrators = append(administrators, d)
		}
	}
	policy := pulumi.All(arns...).ApplyT(func(v []any) string {
		readers := make([]string, 0, len(v)+len(b.args.SecretDeployers))
		for _, a := range v {
			readers = append(readers, a.(string))
		}
		readers = append(readers, b.args.SecretDeployers...)
		return secretResourcePolicy(readers, administrators)
	}).(pulumi.StringOutput)
	restricted, err := secretsmanager.NewSecretPolicy(b.ctx, b.s.logical(part+"-policy"), &secretsmanager.SecretPolicyArgs{
		SecretArn: secret.Arn, Policy: policy,
	}, b.child...)
	if err != nil {
		return err
	}
	b.secretPolicies = append(b.secretPolicies, restricted)
	return nil
}
