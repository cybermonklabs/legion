package aws

import (
	"slices"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/secretsmanager"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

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

func policyDocument(statements ...core.Object) string {
	return core.PyJSON(core.Object{{Key: "Version", Value: "2012-10-17"}, {Key: "Statement", Value: statements}},
		core.PyJSONOptions{EnsureASCII: true})
}

func allow(action, resource any) core.Object {
	return core.Object{{Key: "Effect", Value: "Allow"}, {Key: "Action", Value: action}, {Key: "Resource", Value: resource}}
}

func secretReadPolicy(arns ...string) string {
	var resource any = arns
	if len(arns) == 1 {
		resource = arns[0]
	}
	return policyDocument(allow([]string{"secretsmanager:GetSecretValue"}, resource))
}

func (b *dispatchBuild) newRole(role, service, tagService string, boundary pulumi.StringInput) (*iam.Role, error) {
	return newNamedRole(b.ctx, b.s.logical(role), namedRole{
		physical: b.s.physical(role), path: b.s.iamPath, service: service, tags: b.tags(tagService), boundary: boundary,
	}, b.child)
}

func (b *dispatchBuild) newTaskRole(role, tagService string) (*iam.Role, error) {
	return b.newRole(role, "ecs-tasks.amazonaws.com", tagService, b.args.PermissionsBoundaryArn)
}

func (b *dispatchBuild) resolveTaskRole() error {
	if arn := b.args.TaskRoleArn; arn != nil {
		b.task.arn = arn.ToStringOutput()
		b.task.name = b.task.arn.ApplyT(roleNameOf).(pulumi.StringOutput)
		return nil
	}
	r := namedRole{
		physical: b.s.physical(dispatchTaskRole), path: b.s.iamPath, service: "ecs-tasks.amazonaws.com", tags: b.tags(""),
		boundary: b.args.PermissionsBoundaryArn,
	}
	if b.args.NatsAudience != "" {
		r.trust = b.account.ApplyT(ecsTasksTrustPolicyOf).(pulumi.StringOutput)
	}
	role, err := newNamedRole(b.ctx, b.s.logical(dispatchTaskRole), r, b.child)
	if err != nil {
		return err
	}
	b.task.arn, b.task.name = role.Arn, role.ID()
	return nil
}

func (b *dispatchBuild) taskPolicy(part string, document pulumi.StringInput) (*iam.RolePolicy, error) {
	return newInlinePolicy(b.ctx, b.s.logical(part), b.task.name, document, b.child)
}

func (b *dispatchBuild) attachExecutionPolicy(part string, role *iam.Role) (*iam.RolePolicyAttachment, error) {
	return attachTaskExecutionPolicy(b.ctx, b.s.logical(part), role, b.child)
}

func (b *dispatchBuild) inlinePolicy(part string, role *iam.Role, document pulumi.StringInput) (*iam.RolePolicy, error) {
	return newInlinePolicy(b.ctx, b.s.logical(part), role.ID(), document, b.child)
}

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

func (b *dispatchBuild) secretAdministrators() []string {
	administrators := append([]string{}, b.args.SecretAdministrators...)
	for _, d := range b.args.SecretDeployers {
		if !slices.Contains(administrators, d) {
			administrators = append(administrators, d)
		}
	}
	return administrators
}

func (b *dispatchBuild) restrictSecret(part string, secret *secretsmanager.Secret, roles ...*iam.Role) error {
	if len(b.args.SecretDeployers) == 0 && len(b.args.SecretAdministrators) == 0 {
		return nil
	}
	arns := make([]any, len(roles))
	for i, r := range roles {
		arns[i] = r.Arn
	}
	administrators := b.secretAdministrators()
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
