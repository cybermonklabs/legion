package aws

import (
	"slices"
	"strings"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	brokerTaskRole              = "broker-task"
	brokerExecutionRole         = "broker-exec"
	brokerBootstrapRole         = "db-bootstrap-exec"
	brokerBackupExecutionRole   = "backup-exec"
	brokerBackupTaskRole        = "backup-task"
	brokerBackupScheduleRole    = "backup-schedule"
	brokerAuroraMonitoringRole  = "aurora-monitoring"
	brokerDatabaseUser          = "agent_secrets_broker"
	brokerBackupDatabaseUser    = "agent_secrets_backup"
	brokerDatabaseName          = "agent_secrets"
	brokerDatabaseMasterDefault = "agent_secrets"
)

type brokerIDs struct {
	account, region string
	admins          []string
}

func (id brokerIDs) rolePatterns(path, name string) []string {
	return []string{"arn:aws:iam::" + id.account + ":role" + path + name, "arn:aws:sts::" + id.account + ":assumed-role/" + name + "/*"}
}

func (id brokerIDs) rdsRotation() []string {
	return id.rolePatterns("/aws-service-role/rds.amazonaws.com/", "AWSServiceRoleForRDS")
}

func callerAdministrators(account, arn string) []string {
	if rest, ok := strings.CutPrefix(arn, "arn:aws:sts::"+account+":assumed-role/"); ok {
		role, _, _ := strings.Cut(rest, "/")
		return []string{"arn:aws:iam::" + account + ":role/" + role, "arn:aws:iam::" + account + ":role/*/" + role,
			"arn:aws:sts::" + account + ":assumed-role/" + role + "/*"}
	}
	return []string{arn}
}

func callerIDs(caller awssdk.GetCallerIdentityResultOutput, region pulumi.StringOutput, admins []string) pulumi.AnyOutput {
	return pulumi.All(caller.AccountId(), caller.Arn(), region).ApplyT(func(v []any) brokerIDs {
		id := brokerIDs{account: v[0].(string), region: v[2].(string), admins: admins}
		if len(id.admins) == 0 {
			id.admins = callerAdministrators(id.account, v[1].(string))
		}
		return id
	}).(pulumi.AnyOutput)
}

func keyDeletionWindow(disposable bool) int {
	if disposable {
		return 7
	}
	return 30
}

func (b *brokerBuild) resolveIDs() {
	caller := awssdk.GetCallerIdentityOutput(b.ctx, awssdk.GetCallerIdentityOutputArgs{}, b.invoke)
	b.account = caller.AccountId()
	b.ids = callerIDs(caller, b.region, b.args.Administrators)
}

func (b *brokerBuild) policy(document func(id brokerIDs, v []string) string, others ...pulumi.StringInput) pulumi.StringOutput {
	all := []any{b.ids}
	for _, o := range others {
		all = append(all, o)
	}
	return pulumi.All(all...).ApplyT(func(v []any) string {
		rest := make([]string, len(v)-1)
		for i, s := range v[1:] {
			rest[i] = s.(string)
		}
		return document(v[0].(brokerIDs), rest)
	}).(pulumi.StringOutput)
}

func (b *brokerBuild) patterns(id brokerIDs, role string) []string {
	return id.rolePatterns(b.s.iamPath, b.s.physical(role))
}

func (b *brokerBuild) newBrokerRole(logical, role, path, service, tagService string, boundary pulumi.StringInput, retain bool) (*iam.Role, error) {
	return newNamedRole(b.ctx, b.s.logical(logical), namedRole{
		physical: b.s.physical(role), path: path, service: service, tags: b.tags(tagService), boundary: boundary,
	}, withOpts(b.child, pulumi.RetainOnDelete(retain && b.s.retain)))
}

func (b *brokerBuild) attachExecutionPolicy(logical string, role *iam.Role) (*iam.RolePolicyAttachment, error) {
	return attachTaskExecutionPolicy(b.ctx, b.s.logical(logical), role, b.child)
}

func (b *brokerBuild) inlinePolicy(logical string, role *iam.Role, document pulumi.StringInput) (*iam.RolePolicy, error) {
	return newInlinePolicy(b.ctx, b.s.logical(logical), role.ID(), document, b.child)
}

func secretsManagerDecrypt(region string, keys, secrets any) core.Object {
	return append(allow("kms:Decrypt", keys), core.Field{Key: "Condition", Value: core.Object{
		{Key: "StringEquals", Value: core.Object{
			{Key: "kms:ViaService", Value: "secretsmanager." + region + ".amazonaws.com"},
			{Key: "kms:EncryptionContext:SecretARN", Value: secrets},
		}},
	}})
}

func (b *brokerBuild) runtimePolicies() ([]pulumi.Resource, error) {
	var policies []pulumi.Resource
	if files := b.args.checkedRuntimeFiles(); len(files)+len(b.args.RollbackPolicySecretArns) != 0 {
		arns := make(pulumi.StringArray, 0, len(files)+len(b.args.RollbackPolicySecretArns))
		for _, file := range files {
			arns = append(arns, file.secret)
		}
		checkRollbackARN := checkBrokerSecretARN("rollbackPolicySecretArns")
		for _, secret := range b.args.RollbackPolicySecretArns {
			arns = append(arns, checkedString(secret, checkRollbackARN))
		}
		keys := make(pulumi.StringArray, 0, len(b.args.FileKmsKeyArns))
		for _, key := range b.args.FileKmsKeyArns {
			keys = append(keys, checkedString(key, checkBrokerFileKeyARN))
		}
		doc := pulumi.All(arns, keys, b.region).ApplyT(func(v []any) string {
			fileARNs, keys, region := v[0].([]string), v[1].([]string), v[2].(string)
			secrets := make([]string, 0, len(fileARNs))
			for _, fileARN := range fileARNs {
				if !slices.Contains(secrets, fileARN) {
					secrets = append(secrets, fileARN)
				}
			}
			statements := []core.Object{allow([]string{"secretsmanager:GetSecretValue"}, secrets)}
			if len(keys) != 0 {
				statements = append(statements, secretsManagerDecrypt(region, keys, secrets))
			}
			return policyDocument(statements...)
		}).(pulumi.StringOutput)
		read, err := b.inlinePolicy("broker-task-read-files", b.roles.task, doc)
		if err != nil {
			return nil, err
		}
		policies = append(policies, read)
	}
	if tokens := b.args.roleTokens(); len(tokens) != 0 {
		audiences := make([]string, 0, len(tokens))
		for _, token := range tokens {
			audiences = append(audiences, token.audience)
		}
		mint, err := b.inlinePolicy("broker-task-mint-role-tokens", b.roles.task, pulumi.String(awsRoleTokenPolicy(audiences...)))
		if err != nil {
			return nil, err
		}
		policies = append(policies, mint)
	}
	return policies, nil
}

func connectPolicy(id brokerIDs, resourceID, user string) string {
	return policyDocument(core.Object{
		{Key: "Sid", Value: "SignInAsTheDatabaseUser"}, {Key: "Effect", Value: "Allow"}, {Key: "Action", Value: "rds-db:connect"},
		{Key: "Resource", Value: "arn:aws:rds-db:" + id.region + ":" + id.account + ":dbuser:" + resourceID + "/" + user},
	})
}

func (b *brokerBuild) brokerTaskPolicy(id brokerIDs, key string) string {
	sid := func(sid string, action, resource any) core.Object {
		return core.Object{{Key: "Sid", Value: sid}, {Key: "Effect", Value: "Allow"}, {Key: "Action", Value: action}, {Key: "Resource", Value: resource}}
	}
	return policyDocument(
		sid("ReadAgentSecrets", []string{"secretsmanager:GetSecretValue", "secretsmanager:DescribeSecret"}, b.namespaceArn(id)+"*"),
		sid("ListAgentSecrets", []string{"secretsmanager:ListSecrets"}, "*"),
		sid("ResolveKeyAliases", []string{"kms:ListAliases"}, "*"),
		sid("DecryptAgentSecrets", []string{"kms:Decrypt", "kms:DescribeKey"}, key),
	)
}

func (b *brokerBuild) namespaceArn(id brokerIDs) string {
	return "arn:aws:secretsmanager:" + id.region + ":" + id.account + ":secret:" + b.s.secretsPrefix
}

var deniedKeyActions = []string{
	"kms:Decrypt", "kms:Encrypt", "kms:ReEncrypt*", "kms:GenerateDataKey*", "kms:CreateGrant", "kms:RetireGrant",
	"kms:RevokeGrant", "kms:PutKeyPolicy", "kms:ScheduleKeyDeletion", "kms:DisableKey", "kms:EnableKey",
	"kms:DisableKeyRotation", "kms:UpdateKeyDescription", "kms:TagResource", "kms:UntagResource", "kms:UpdateAlias", "kms:DeleteAlias",
}

func arnCondition(op string, patterns []string) core.Object {
	return core.Object{{Key: op, Value: core.Object{{Key: "aws:PrincipalArn", Value: patterns}}}}
}

func denyCondition(patterns []string) core.Object {
	return append(arnCondition("ArnNotLike", patterns), core.Field{Key: "Null", Value: core.Object{{Key: "aws:PrincipalArn", Value: "false"}}})
}

func everyone() core.Object { return core.Object{{Key: "AWS", Value: "*"}} }

func (b *brokerBuild) keyPolicy(id brokerIDs, policyID string, grants []core.Object, grantees []string, denyExcept ...core.Field) string {
	return keyPolicy(id, policyID, grants, grantees, b.args.MetadataReaders, b.s.metadataSid, denyExcept...)
}

func keyPolicy(id brokerIDs, policyID string, grants []core.Object, grantees, metadataReaders []string, metadataSid string,
	denyExcept ...core.Field,
) string {
	root := core.Object{{Key: "AWS", Value: "arn:aws:iam::" + id.account + ":root"}}
	statements := []core.Object{{
		{Key: "Sid", Value: "AgentSecretsAdministrators"}, {Key: "Effect", Value: "Allow"}, {Key: "Principal", Value: root},
		{Key: "Action", Value: "kms:*"}, {Key: "Resource", Value: "*"}, {Key: "Condition", Value: arnCondition("ArnLike", id.admins)},
	}}
	statements = append(statements, grants...)
	if len(metadataReaders) > 0 {
		statements = append(statements, core.Object{
			{Key: "Sid", Value: metadataSid}, {Key: "Effect", Value: "Allow"}, {Key: "Principal", Value: root},
			{Key: "Action", Value: []string{"kms:DescribeKey", "kms:GetKeyPolicy", "kms:GetKeyRotationStatus", "kms:ListResourceTags"}},
			{Key: "Resource", Value: "*"}, {Key: "Condition", Value: arnCondition("ArnLike", metadataReaders)},
		})
	}
	statements = append(statements, core.Object{
		{Key: "Sid", Value: "DenyEveryoneElse"}, {Key: "Effect", Value: "Deny"}, {Key: "Principal", Value: everyone()},
		{Key: "Action", Value: deniedKeyActions}, {Key: "Resource", Value: "*"},
		{Key: "Condition", Value: append(denyCondition(append(slices.Clone(id.admins), grantees...)), denyExcept...)},
	})
	return core.PyJSON(core.Object{{Key: "Version", Value: "2012-10-17"}, {Key: "Id", Value: policyID}, {Key: "Statement", Value: statements}},
		core.PyJSONOptions{EnsureASCII: true})
}

func managedSecretGrants(id brokerIDs) []core.Object {
	inAccount := func() core.Object {
		return core.Object{{Key: "kms:CallerAccount", Value: id.account}, {Key: "kms:ViaService", Value: "secretsmanager." + id.region + ".amazonaws.com"}}
	}
	return []core.Object{
		{
			{Key: "Sid", Value: "SecretsManagerServiceUse"}, {Key: "Effect", Value: "Allow"},
			{Key: "Principal", Value: core.Object{{Key: "Service", Value: "secretsmanager.amazonaws.com"}}},
			{Key: "Action", Value: []string{"kms:Encrypt", "kms:Decrypt", "kms:ReEncrypt*", "kms:GenerateDataKey*", "kms:DescribeKey", "kms:CreateGrant"}},
			{Key: "Resource", Value: "*"}, {Key: "Condition", Value: core.Object{{Key: "StringEquals", Value: inAccount()}}},
		},
		{
			{Key: "Sid", Value: "RdsManagedSecretRotation"}, {Key: "Effect", Value: "Allow"}, {Key: "Principal", Value: everyone()},
			{Key: "Action", Value: []string{"kms:Decrypt", "kms:GenerateDataKey*"}}, {Key: "Resource", Value: "*"},
			{Key: "Condition", Value: append(core.Object{
				{Key: "StringEquals", Value: inAccount()},
				{Key: "StringLike", Value: core.Object{{Key: "kms:EncryptionContext:SecretARN", Value: "arn:aws:secretsmanager:" + id.region + ":" + id.account + ":secret:rds!cluster-*"}}},
			}, arnCondition("ArnLike", id.rdsRotation())...)},
		},
	}
}

func (b *brokerBuild) agentSecretsKeyPolicy(id brokerIDs) string {
	viaSM := "secretsmanager." + id.region + ".amazonaws.com"
	readers := append(b.patterns(id, brokerTaskRole), b.patterns(id, brokerBootstrapRole)...)
	inAccount := func(extra ...core.Field) core.Object {
		return append(core.Object{{Key: "kms:CallerAccount", Value: id.account}, {Key: "kms:ViaService", Value: viaSM}}, extra...)
	}
	allowAll := func(sid string, action any, condition core.Object) core.Object {
		return core.Object{{Key: "Sid", Value: sid}, {Key: "Effect", Value: "Allow"}, {Key: "Principal", Value: everyone()},
			{Key: "Action", Value: action}, {Key: "Resource", Value: "*"}, {Key: "Condition", Value: condition}}
	}
	rds := id.rdsRotation()
	grants := append([]core.Object{
		allowAll("BrokerDecryptViaSecretsManager", []string{"kms:Decrypt", "kms:DescribeKey"},
			append(core.Object{{Key: "StringEquals", Value: inAccount()}}, arnCondition("ArnLike", readers)...)),
	}, managedSecretGrants(id)...)
	users := b.args.KeyUserRoleArns
	if len(users) > 0 {
		tag := core.Field{Key: "aws:PrincipalTag/" + b.s.accessTag.Key, Value: b.s.accessTag.Value}
		grants = append(grants,
			allowAll("UserSetEncryptViaSecretsManager", []string{"kms:GenerateDataKey", "kms:Decrypt"}, append(core.Object{
				{Key: "StringEquals", Value: inAccount(tag)},
				{Key: "StringLike", Value: core.Object{{Key: "kms:EncryptionContext:SecretARN", Value: b.namespaceArn(id) + "*"}}},
			}, arnCondition("ArnLike", users)...)),
			allowAll("UserSetDescribeKey", "kms:DescribeKey", append(core.Object{
				{Key: "StringEquals", Value: core.Object{{Key: "kms:CallerAccount", Value: id.account}, tag}},
			}, arnCondition("ArnLike", users)...)),
		)
	}
	grantees := append(append(slices.Clone(readers), rds...), users...)
	if b.args.ExistingDatabase == nil && !b.s.storageAwsManagedKey {
		return b.keyPolicy(id, b.s.base+"-key-policy", grants, grantees, core.Field{
			Key: "StringNotEqualsIfExists",
			Value: core.Object{{Key: "aws:PrincipalServiceName", Value: []string{
				"rds.amazonaws.com", "storage.rds.amazonaws.com", "ebs.amazonaws.com",
			}}},
		})
	}
	return b.keyPolicy(id, b.s.base+"-key-policy", grants, grantees)
}

func (b *brokerBuild) backupKeyPolicy(id brokerIDs) string {
	writers := b.patterns(id, brokerBackupTaskRole)
	grant := core.Object{
		{Key: "Sid", Value: "BackupWriteViaS3"}, {Key: "Effect", Value: "Allow"}, {Key: "Principal", Value: everyone()},
		{Key: "Action", Value: []string{"kms:GenerateDataKey*", "kms:Decrypt", "kms:DescribeKey"}}, {Key: "Resource", Value: "*"},
		{Key: "Condition", Value: append(core.Object{{Key: "StringEquals", Value: core.Object{
			{Key: "kms:CallerAccount", Value: id.account}, {Key: "kms:ViaService", Value: "s3." + id.region + ".amazonaws.com"},
		}}}, arnCondition("ArnLike", writers)...)},
	}
	return b.keyPolicy(id, b.s.base+"-backup-key-policy", []core.Object{grant}, writers)
}

var rdsRotationActions = []string{
	"secretsmanager:PutSecretValue", "secretsmanager:UpdateSecret", "secretsmanager:UpdateSecretVersionStage",
	"secretsmanager:DeleteSecret", "secretsmanager:RotateSecret", "secretsmanager:TagResource",
}

func (b *brokerBuild) masterSecretPolicy(id brokerIDs) string {
	readers := b.patterns(id, brokerBootstrapRole)
	return masterSecretPolicy(id, readers, everyone())
}

func masterSecretPolicy(id brokerIDs, readers []string, readPrincipal core.Object) string {
	deny := func(sid string, action any, allowed []string) core.Object {
		return core.Object{
			{Key: "Sid", Value: sid}, {Key: "Effect", Value: "Deny"}, {Key: "Principal", Value: everyone()},
			{Key: "Action", Value: action}, {Key: "Resource", Value: "*"},
			{Key: "Condition", Value: denyCondition(allowed)},
		}
	}
	var others []string
	for _, a := range secretMutations {
		if !slices.Contains(rdsRotationActions, a) {
			others = append(others, a)
		}
	}
	return policyDocument(
		core.Object{
			{Key: "Sid", Value: "BrokerReads"}, {Key: "Effect", Value: "Allow"}, {Key: "Principal", Value: readPrincipal},
			{Key: "Action", Value: "secretsmanager:GetSecretValue"}, {Key: "Resource", Value: "*"}, {Key: "Condition", Value: arnCondition("ArnLike", readers)},
		},
		deny("DenyValueToEveryoneElse", "secretsmanager:GetSecretValue", readers),
		deny("DenyMutationToNonAdministrators", others, id.admins),
		deny("DenyRotationActionsToNonAdministratorsOrRds", rdsRotationActions, append(slices.Clone(id.admins), id.rdsRotation()...)),
	)
}

func (b *brokerBuild) backupBucketPolicy(id brokerIDs, bucket string) string {
	arn := "arn:aws:s3:::" + bucket
	resources := []string{arn, arn + "/*"}
	deny := func(sid string, action core.Field, exempt []string) core.Object {
		return core.Object{
			{Key: "Sid", Value: sid}, {Key: "Effect", Value: "Deny"}, {Key: "Principal", Value: "*"}, action,
			{Key: "Resource", Value: resources},
			{Key: "Condition", Value: denyCondition(exempt)},
		}
	}
	return policyDocument(
		core.Object{
			{Key: "Sid", Value: "DenyInsecureTransport"}, {Key: "Effect", Value: "Deny"}, {Key: "Principal", Value: "*"},
			{Key: "Action", Value: "s3:*"}, {Key: "Resource", Value: resources},
			{Key: "Condition", Value: core.Object{{Key: "Bool", Value: core.Object{{Key: "aws:SecureTransport", Value: "false"}}}}},
		},
		deny("DenyMutationToNonAdministrators", core.Field{Key: "NotAction", Value: []string{"s3:Get*", "s3:List*", "s3:PutObject"}}, id.admins),
		deny("DenyWritesToAllButTheDumpTask", core.Field{Key: "Action", Value: []string{"s3:PutObject"}},
			append(slices.Clone(id.admins), b.patterns(id, brokerBackupTaskRole)...)),
	)
}
