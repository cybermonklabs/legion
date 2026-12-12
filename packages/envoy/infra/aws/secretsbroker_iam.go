package aws

import (
	"slices"
	"strings"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// The role names a SecretsBroker gives its roles, each <namePrefix><name>-<role name> under
// iamPath (the Aurora monitoring role at /). They are a contract: every policy names the roles by
// these names before they exist, and an operator whose own resource policies name a role builds its
// ARN from them (README.md, "aws:SecretsBroker").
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

// brokerIDs holds the account, region and administrator patterns used by broker and Dispatch policies.
type brokerIDs struct {
	account, region string
	admins          []string
}

// rolePatterns are a role's ARN under path and its sessions' ARN, which carries no path.
func (id brokerIDs) rolePatterns(path, name string) []string {
	return []string{"arn:aws:iam::" + id.account + ":role" + path + name, "arn:aws:sts::" + id.account + ":assumed-role/" + name + "/*"}
}

func (id brokerIDs) rdsRotation() []string {
	return id.rolePatterns("/aws-service-role/rds.amazonaws.com/", "AWSServiceRoleForRDS")
}

// callerAdministrators are the patterns of the identity applying the stack, when the operator
// names no administrator: its role under any path and its sessions, or the IAM user it is.
func callerAdministrators(account, arn string) []string {
	if rest, ok := strings.CutPrefix(arn, "arn:aws:sts::"+account+":assumed-role/"); ok {
		role, _, _ := strings.Cut(rest, "/")
		return []string{"arn:aws:iam::" + account + ":role/" + role, "arn:aws:iam::" + account + ":role/*/" + role,
			"arn:aws:sts::" + account + ":assumed-role/" + role + "/*"}
	}
	return []string{arn}
}

// resolveIDs sets account and ids, the broker's brokerIDs as one output.
func (b *brokerBuild) resolveIDs() {
	caller := awssdk.GetCallerIdentityOutput(b.ctx, awssdk.GetCallerIdentityOutputArgs{}, b.invoke)
	b.account = caller.AccountId()
	b.ids = pulumi.All(caller.AccountId(), caller.Arn(), b.region).ApplyT(func(v []any) brokerIDs {
		id := brokerIDs{account: v[0].(string), region: v[2].(string), admins: b.args.Administrators}
		if len(id.admins) == 0 {
			id.admins = callerAdministrators(id.account, v[1].(string))
		}
		return id
	}).(pulumi.AnyOutput)
}

// policy is document rendered from the broker's ids and the values of others.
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

// newBrokerRole registers <name>-<logical>, the role <namePrefix><name>-<role> under path that
// service assumes, with boundary (none when nil), kept on removal with retainRolesOnDelete.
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

// connectPolicy lets a task role sign in to the database by IAM token as user alone.
func connectPolicy(id brokerIDs, resourceID, user string) string {
	return policyDocument(core.Object{
		{Key: "Sid", Value: "SignInAsTheDatabaseUser"}, {Key: "Effect", Value: "Allow"}, {Key: "Action", Value: "rds-db:connect"},
		{Key: "Resource", Value: "arn:aws:rds-db:" + id.region + ":" + id.account + ":dbuser:" + resourceID + "/" + user},
	})
}

// brokerTaskPolicy is what the broker itself may do: list the agent secrets' namespace with its
// tags and keys, read and describe one secret, resolve key aliases, and decrypt through its key.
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

// The key-policy actions everyone outside a key's administrators and grantees is denied: every use
// and every policy, lifecycle, grant, tag and alias change. Metadata reads are not denied here, and
// no IAM policy can grant them: the key policy's root statement admits the administrators alone, so
// only the principals its own statements name, metadataReaders among them, describe the key.
var deniedKeyActions = []string{
	"kms:Decrypt", "kms:Encrypt", "kms:ReEncrypt*", "kms:GenerateDataKey*", "kms:CreateGrant", "kms:RetireGrant",
	"kms:RevokeGrant", "kms:PutKeyPolicy", "kms:ScheduleKeyDeletion", "kms:DisableKey", "kms:EnableKey",
	"kms:DisableKeyRotation", "kms:UpdateKeyDescription", "kms:TagResource", "kms:UntagResource", "kms:UpdateAlias", "kms:DeleteAlias",
}

func arnCondition(op string, patterns []string) core.Object {
	return core.Object{{Key: op, Value: core.Object{{Key: "aws:PrincipalArn", Value: patterns}}}}
}

// denyCondition is a Deny's condition: the request carries a principal ARN, and it matches none of
// patterns.
func denyCondition(patterns []string) core.Object {
	return append(arnCondition("ArnNotLike", patterns), core.Field{Key: "Null", Value: core.Object{{Key: "aws:PrincipalArn", Value: "false"}}})
}

// rdsStorageServices are the service principals that call KMS themselves for an Aurora cluster's
// storage under a customer managed key, each acting under a grant scoped to the cluster
// (aws:rds:dbc-id) or to one of its instance's volumes (aws:ebs:id):
//   - rds.amazonaws.com holds the grant the cluster's creator makes through RDS;
//   - storage.rds.amazonaws.com uses that grant for the cluster volume and creates one for
//     rds.<region>.amazonaws.com from it;
//   - ebs.amazonaws.com decrypts each instance volume's data key when the volume attaches, under the
//     grants EC2 creates for that volume.
//
// A grant cannot override an explicit Deny, and these calls carry a principal ARN, so the Deny
// refuses them unless it exempts them. It exempts them by aws:PrincipalServiceName, which only a
// service principal's own request carries. No Allow in the policy names them, so all they can do is
// what those grants allow. Their calls carry no aws:SourceAccount (a store comes up under a Deny of
// every service call that carries one), and testing found no account condition key that admits them.
var rdsStorageServices = []string{"rds.amazonaws.com", "storage.rds.amazonaws.com", "ebs.amazonaws.com"}

func everyone() core.Object { return core.Object{{Key: "AWS", Value: "*"}} }

// keyPolicy is a key's policy: the administrators hold kms:*, then grants, then the metadata reads,
// then a Deny of every use and change to everyone who is neither an administrator nor a grantee nor
// one of services, the service principals a grant on the key admits.
func (b *brokerBuild) keyPolicy(id brokerIDs, policyID string, grants []core.Object, grantees, services []string) string {
	return keyPolicy(id, policyID, grants, grantees, services, b.args.MetadataReaders, b.s.metadataSid)
}

func keyPolicy(id brokerIDs, policyID string, grants []core.Object, grantees, services, metadataReaders []string, metadataSid string) string {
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
	deny := denyCondition(append(slices.Clone(id.admins), grantees...))
	if len(services) > 0 {
		deny = append(deny, core.Field{Key: "StringNotEqualsIfExists", Value: core.Object{{Key: "aws:PrincipalServiceName", Value: services}}})
	}
	statements = append(statements, core.Object{
		{Key: "Sid", Value: "DenyEveryoneElse"}, {Key: "Effect", Value: "Deny"}, {Key: "Principal", Value: everyone()},
		{Key: "Action", Value: deniedKeyActions}, {Key: "Resource", Value: "*"}, {Key: "Condition", Value: deny},
	})
	return core.PyJSON(core.Object{{Key: "Version", Value: "2012-10-17"}, {Key: "Id", Value: policyID}, {Key: "Statement", Value: statements}},
		core.PyJSONOptions{EnsureASCII: true})
}

// managedSecretGrants are the grants every key of an RDS-managed master secret carries beside its
// readers: Secrets Manager uses the key for itself, and RDS rotates the secret under it.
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

// agentSecretsKeyPolicy is the agent secrets' key: the broker's task role and the bootstrap's
// execution role decrypt through Secrets Manager, Secrets Manager uses it for itself, RDS rotates
// the managed master secret under it and, when the component's own store keeps its storage under
// it, uses it for that storage through its grants, and keyUserRoleArns, while tagged, create and
// update agent secrets under it.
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
	var services []string
	if b.args.ExistingDatabase == nil && !b.s.storageAwsManagedKey {
		services = rdsStorageServices
	}
	return b.keyPolicy(id, b.s.base+"-key-policy", grants, grantees, services)
}

// backupKeyPolicy is the dumps' key: the dump task's role encrypts through S3 and nobody else
// but the administrators touches it.
func (b *brokerBuild) backupKeyPolicy(id brokerIDs) string {
	writers := b.patterns(id, brokerBackupTaskRole)
	grant := core.Object{
		{Key: "Sid", Value: "BackupWriteViaS3"}, {Key: "Effect", Value: "Allow"}, {Key: "Principal", Value: everyone()},
		{Key: "Action", Value: []string{"kms:GenerateDataKey*", "kms:Decrypt", "kms:DescribeKey"}}, {Key: "Resource", Value: "*"},
		{Key: "Condition", Value: append(core.Object{{Key: "StringEquals", Value: core.Object{
			{Key: "kms:CallerAccount", Value: id.account}, {Key: "kms:ViaService", Value: "s3." + id.region + ".amazonaws.com"},
		}}}, arnCondition("ArnLike", writers)...)},
	}
	return b.keyPolicy(id, b.s.base+"-backup-key-policy", []core.Object{grant}, writers, nil)
}

// rdsRotationActions are the writes RDS makes on its managed master secret routinely: rotation,
// deletion with the cluster and tagging.
var rdsRotationActions = []string{
	"secretsmanager:PutSecretValue", "secretsmanager:UpdateSecret", "secretsmanager:UpdateSecretVersionStage",
	"secretsmanager:DeleteSecret", "secretsmanager:RotateSecret", "secretsmanager:TagResource",
}

// masterSecretPolicy is the RDS-managed master secret's resource policy: only the bootstrap's
// execution role reads it, only administrators change it, and RDS keeps its routine writes.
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

// backupBucketPolicy grants nothing: it refuses plain HTTP, every action but reads and PutObject to
// everyone but the administrators, and PutObject to everyone but them and the dump task's role.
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
