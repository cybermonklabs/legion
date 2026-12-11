package aws

import (
	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/kms"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/rds"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/secretsmanager"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// auroraEngineVersion is the Aurora PostgreSQL the database the component makes runs: 16, the
// major the Dispatch tasks' client image is built for.
const auroraEngineVersion = "16.11"

// auroraMasterUsername is the master login of the database the component makes.
const auroraMasterUsername = "dispatch_admin"

// newAurora registers the database Dispatch runs on when the operator names none: <name>-db, an
// Aurora PostgreSQL Serverless v2 cluster on the task's private subnets alone (<name>-db-subnets),
// behind its own group <name>-db-sg, storage encrypted, the master's password in a secret RDS
// manages, seven days of backups and a final snapshot on delete, deletion-protected and protected
// under deletionProtection; and its one writer, <name>-db-writer.
func (b *dispatchBuild) newAurora() (databaseServer, error) {
	s := b.s
	tags := b.tags("-db")
	group, err := ec2.NewSecurityGroup(b.ctx, s.logical("db-sg"), &ec2.SecurityGroupArgs{
		VpcId: b.vpcId, Description: pulumi.String("The database of Dispatch " + s.base), Tags: tags,
	}, b.child...)
	if err != nil {
		return databaseServer{}, err
	}
	subnets, err := rds.NewSubnetGroup(b.ctx, s.logical("db-subnets"), &rds.SubnetGroupArgs{
		Name: pulumi.String(s.physical("db")), SubnetIds: b.subnetIds, Tags: tags,
	}, b.child...)
	if err != nil {
		return databaseServer{}, err
	}
	mode := b.args.DatabaseMasterSecretProtection
	var ids pulumi.AnyOutput
	if mode != "none" {
		caller := awssdk.GetCallerIdentityOutput(b.ctx, awssdk.GetCallerIdentityOutputArgs{}, b.invoke)
		ids = pulumi.All(caller.AccountId(), caller.Arn(), b.region).ApplyT(func(v []any) brokerIDs {
			account, arn, region := v[0].(string), v[1].(string), v[2].(string)
			admins := b.secretAdministrators()
			if len(admins) == 0 {
				admins = callerAdministrators(account, arn)
			}
			return brokerIDs{account: account, region: region, admins: admins}
		}).(pulumi.AnyOutput)
	}
	readers := func(id brokerIDs) []string {
		return id.rolePatterns(s.iamPath, s.physical(dispatchBootstrapExecutionRole))
	}
	var masterKey *kms.Key
	var bootstrapKeyPolicy *iam.RolePolicy
	if mode == "" || mode == "key-and-policy" {
		policy := ids.ApplyT(func(value any) string {
			id := value.(brokerIDs)
			via := core.Object{{Key: "kms:CallerAccount", Value: id.account}, {Key: "kms:ViaService", Value: "secretsmanager." + id.region + ".amazonaws.com"}}
			grant := func(sid string, principal core.Object, actions []string, condition core.Object) core.Object {
				return core.Object{{Key: "Sid", Value: sid}, {Key: "Effect", Value: "Allow"}, {Key: "Principal", Value: principal},
					{Key: "Action", Value: actions}, {Key: "Resource", Value: "*"}, {Key: "Condition", Value: condition}}
			}
			rotation := id.rdsRotation()
			grants := []core.Object{
				grant("BootstrapDecryptViaSecretsManager", core.Object{{Key: "AWS", Value: "arn:aws:iam::" + id.account + ":root"}}, []string{"kms:Decrypt", "kms:DescribeKey"},
					append(core.Object{{Key: "StringEquals", Value: via}}, arnCondition("ArnLike", readers(id))...)),
				grant("SecretsManagerServiceUse", core.Object{{Key: "Service", Value: "secretsmanager.amazonaws.com"}},
					[]string{"kms:Encrypt", "kms:Decrypt", "kms:ReEncrypt*", "kms:GenerateDataKey*", "kms:DescribeKey", "kms:CreateGrant"},
					core.Object{{Key: "StringEquals", Value: via}}),
				grant("RdsManagedSecretRotation", everyone(), []string{"kms:Decrypt", "kms:GenerateDataKey*"},
					append(core.Object{{Key: "StringEquals", Value: via}, {Key: "StringLike", Value: core.Object{
						{Key: "kms:EncryptionContext:SecretARN", Value: "arn:aws:secretsmanager:" + id.region + ":" + id.account + ":secret:rds!cluster-*"},
					}}}, arnCondition("ArnLike", rotation)...)),
			}
			return keyPolicy(id, s.base+"-database-master-key-policy", grants, append(readers(id), rotation...), nil, "")
		}).(pulumi.StringOutput)
		window := 30
		if s.disposable {
			window = 7
		}
		masterKey, err = kms.NewKey(b.ctx, s.logical("database-master-key"), &kms.KeyArgs{
			Description: pulumi.String("Dispatch database master secret"), EnableKeyRotation: pulumi.Bool(true), Policy: policy, Tags: tags,
			DeletionWindowInDays: pulumi.Int(window),
		}, withOpts(b.child, pulumi.Protect(s.protect), pulumi.RetainOnDelete(!s.disposable))...)
		if err != nil {
			return databaseServer{}, err
		}
		document := pulumi.All(masterKey.Arn, b.region).ApplyT(func(v []any) string {
			return policyDocument(core.Object{
				{Key: "Effect", Value: "Allow"}, {Key: "Action", Value: []string{"kms:Decrypt", "kms:DescribeKey"}},
				{Key: "Resource", Value: v[0].(string)},
				{Key: "Condition", Value: core.Object{{Key: "StringEquals", Value: core.Object{
					{Key: "kms:ViaService", Value: "secretsmanager." + v[1].(string) + ".amazonaws.com"},
				}}}},
			})
		}).(pulumi.StringOutput)
		bootstrapKeyPolicy, err = newInlinePolicy(b.ctx, s.logical("bootstrap-master-key-decrypt"), b.roles.bootstrap.ID(), document, withOpts(b.child, pulumi.Protect(s.protect)))
		if err != nil {
			return databaseServer{}, err
		}
	}
	args := &rds.ClusterArgs{
		ClusterIdentifier:        pulumi.String(s.physical("db")),
		Engine:                   pulumi.String("aurora-postgresql"),
		EngineMode:               pulumi.String("provisioned"),
		EngineVersion:            pulumi.String(auroraEngineVersion),
		MasterUsername:           pulumi.String(auroraMasterUsername),
		ManageMasterUserPassword: pulumi.Bool(true),
		DbSubnetGroupName:        subnets.Name,
		VpcSecurityGroupIds:      pulumi.StringArray{group.ID()},
		Serverlessv2ScalingConfiguration: rds.ClusterServerlessv2ScalingConfigurationArgs{
			MinCapacity: pulumi.Float64(s.minCapacity), MaxCapacity: pulumi.Float64(s.maxCapacity),
		},
		StorageEncrypted:      pulumi.Bool(true),
		DeletionProtection:    pulumi.Bool(s.protect),
		BackupRetentionPeriod: pulumi.Int(7),
		CopyTagsToSnapshot:    pulumi.Bool(true),
		Tags:                  tags,
	}
	if masterKey != nil {
		args.MasterUserSecretKmsKeyId = masterKey.Arn
	}
	if s.disposable {
		args.SkipFinalSnapshot = pulumi.Bool(true)
	} else {
		args.FinalSnapshotIdentifier = pulumi.String(s.physical("db-final"))
	}
	cluster, err := rds.NewCluster(b.ctx, s.logical("db"), args, withOpts(b.child, pulumi.Protect(s.protect))...)
	if err != nil {
		return databaseServer{}, err
	}
	writer, err := rds.NewClusterInstance(b.ctx, s.logical("db-writer"), &rds.ClusterInstanceArgs{
		ClusterIdentifier:  cluster.ID(),
		Identifier:         pulumi.String(s.physical("db-writer")),
		InstanceClass:      pulumi.String("db.serverless"),
		Engine:             rds.EngineTypeAuroraPostgresql,
		EngineVersion:      pulumi.String(auroraEngineVersion),
		PubliclyAccessible: pulumi.Bool(false),
		Tags:               tags,
	}, withOpts(b.child, pulumi.DeleteBeforeReplace(true))...)
	if err != nil {
		return databaseServer{}, err
	}
	// RDS creates the managed master secret with the cluster; its value is JSON with the password.
	secret := cluster.MasterUserSecrets.Index(pulumi.Int(0)).SecretArn().Elem()
	var secretPolicy *secretsmanager.SecretPolicy
	if mode != "none" {
		policy := ids.ApplyT(func(value any) string {
			id := value.(brokerIDs)
			return masterSecretPolicy(id, readers(id), core.Object{{Key: "AWS", Value: "arn:aws:iam::" + id.account + ":root"}})
		}).(pulumi.StringOutput)
		secretPolicy, err = secretsmanager.NewSecretPolicy(b.ctx, s.logical("database-master-secret-policy"), &secretsmanager.SecretPolicyArgs{
			SecretArn: secret, Policy: policy,
		}, b.child...)
		if err != nil {
			return databaseServer{}, err
		}
	}
	// The bootstrap connects once the writer exists.
	endpoint := pulumi.All(cluster.Endpoint, writer.ID()).ApplyT(func(v []any) string { return v[0].(string) }).(pulumi.StringOutput)
	if secretPolicy != nil {
		endpoint = pulumi.All(endpoint, secretPolicy.ID()).ApplyT(func(v []any) string { return v[0].(string) }).(pulumi.StringOutput)
	}
	if bootstrapKeyPolicy != nil {
		endpoint = pulumi.All(endpoint, bootstrapKeyPolicy.ID()).ApplyT(func(v []any) string { return v[0].(string) }).(pulumi.StringOutput)
	}
	return databaseServer{
		endpoint:        endpoint,
		masterValueFrom: pulumi.Sprintf("%s:password::", secret),
		masterSecretArn: secret,
		masterUsername:  auroraMasterUsername,
		securityGroup:   group.ID().ToStringOutput(),
		connectRoles:    pulumi.StringArray{}.ToStringArrayOutput(),
	}, nil
}
