package aws

import (
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/kms"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/rds"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/s3"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/secretsmanager"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	// brokerAuroraEngineVersion is the Aurora PostgreSQL the broker's store runs, and
	// brokerPostgresImage the client of the same major the bootstrap runs; the dump runs that
	// client by digest, so nothing that reads the whole store moves under it.
	brokerAuroraEngineVersion = "17.11"
	brokerPostgresImage       = "postgres:17.11-alpine"
	brokerPostgresDumpImage   = "postgres:17.11-alpine@sha256:266d3c257594e195b309ae9d1805e54c788f1d7b375f56bf6c367aac6c917e7b"
	// rdsCABundleFile is where the bootstrap and the dump write the region's RDS CA bundle.
	rdsCABundleFile = "/tmp/rds-ca-bundle.pem"
)

// rdsGlobalBundle is Amazon's RDS CA bundle for every region (the worker image's
// packages/envoy/docker/rds-global-bundle.pem); regionCABundle picks a region's out of it.
//
//go:embed rds-global-bundle.pem
var rdsGlobalBundle []byte

// regionCABundle is region's RDS root CAs in the global bundle's order, as PEM joined by newlines
// with no trailing newline, so the tasks verify the server with region's roots alone. component is
// the calling component's type, which a refusal names.
func regionCABundle(component, region string) (string, error) {
	var certs []string
	for rest := rdsGlobalBundle; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return "", err
		}
		if strings.Contains(cert.Subject.CommonName, "Amazon RDS "+region+" Root CA") {
			certs = append(certs, strings.TrimRight(string(pem.EncodeToMemory(block)), "\n"))
		}
	}
	if len(certs) == 0 {
		return "", fmt.Errorf("%s: the RDS CA bundle holds no root CA of region %s", component, region)
	}
	return strings.Join(certs, "\n"), nil
}

// newKeys registers the agent secrets' key and its alias (<name>-kms-key, alias/<namePrefix><name>)
// and the dumps' key and its alias (<name>-backup-kms-key, alias/<namePrefix><name>-pg-backups),
// each protected under deletionProtection; the agent secrets' key is also kept on removal unless
// disposable, since a key pending deletion can decrypt nothing, not even to re-key a secret away.
func (b *brokerBuild) newKeys() error {
	s := b.s
	protect := pulumi.Protect(s.protect)
	keep := pulumi.RetainOnDelete(!s.disposable)
	window := 30
	if s.disposable {
		window = 7
	}
	var err error
	b.key, err = kms.NewKey(b.ctx, s.logical("kms-key"), &kms.KeyArgs{
		Description:          pulumi.String(s.environment + " agent secrets; decrypted via Secrets Manager for the broker roles; administrators hold kms:*"),
		DeletionWindowInDays: pulumi.Int(window),
		EnableKeyRotation:    pulumi.Bool(true),
		Policy:               b.policy(func(id brokerIDs, _ []string) string { return b.agentSecretsKeyPolicy(id) }),
		Tags:                 b.tags(""),
	}, withOpts(b.child, protect, keep)...)
	if err != nil {
		return err
	}
	if _, err := kms.NewAlias(b.ctx, s.logical("kms-key-alias"), &kms.AliasArgs{
		Name: pulumi.String("alias/" + s.base), TargetKeyId: b.key.ID(),
	}, withOpts(b.child, protect, keep)...); err != nil {
		return err
	}
	b.backupKey, err = kms.NewKey(b.ctx, s.logical("backup-kms-key"), &kms.KeyArgs{
		Description:       pulumi.String("Encryption key for " + s.name + " broker Postgres backup data"),
		EnableKeyRotation: pulumi.Bool(true),
		Policy:            b.policy(func(id brokerIDs, _ []string) string { return b.backupKeyPolicy(id) }),
		Tags:              b.tags("-backup"),
	}, withOpts(b.child, protect)...)
	if err != nil {
		return err
	}
	_, err = kms.NewAlias(b.ctx, s.logical("backup-kms-key-alias"), &kms.AliasArgs{
		Name: pulumi.Sprintf("alias/%s", b.backupBucketName()), TargetKeyId: b.backupKey.KeyId,
	}, withOpts(b.child, protect)...)
	return err
}

// backupBucketName is the dump bucket's name, <namePrefix><name>-pg-backups, with the account and
// region after it when namePrefix is unset (uniqueBucketName).
func (b *brokerBuild) backupBucketName() pulumi.StringOutput {
	return uniqueBucketName(b.s.physical("pg-backups"), b.args.NamePrefix != "", b.account, b.region)
}

// newBackupBucket registers <name>-backup-bucket (backupBucketName): private, versioned, encrypted
// under the dumps' key, current dumps kept 365 days and noncurrent ones 90, written only by the
// dump task and changed only by the administrators, protected under deletionProtection.
func (b *brokerBuild) newBackupBucket() error {
	s := b.s
	p := s.logical("backup")
	var err error
	b.backupBucket, err = newPrivateBucket(b.ctx, p+"-bucket", p, privateBucket{
		physical: b.backupBucketName(), forceDestroy: s.disposable, tags: b.tags("-backup"),
		bucketOpts: []pulumi.ResourceOption{pulumi.Protect(s.protect)},
		policy: b.policy(func(id brokerIDs, v []string) string { return b.backupBucketPolicy(id, v[0]) },
			b.backupBucketName()),
	}, true, &s3.BucketServerSideEncryptionConfigurationRuleArgs{
		ApplyServerSideEncryptionByDefault: s3.BucketServerSideEncryptionConfigurationRuleApplyServerSideEncryptionByDefaultArgs{
			KmsMasterKeyId: b.backupKey.Arn, SseAlgorithm: pulumi.String("aws:kms"),
		},
		BucketKeyEnabled: pulumi.Bool(true),
	}, b.child)
	if err != nil {
		return err
	}
	versioning, err := s3.NewBucketVersioningV2(b.ctx, p+"-versioning", &s3.BucketVersioningV2Args{
		Bucket: b.backupBucket.ID(), VersioningConfiguration: s3.BucketVersioningV2VersioningConfigurationArgs{Status: pulumi.String("Enabled")},
	}, b.child...)
	if err != nil {
		return err
	}
	_, err = s3.NewBucketLifecycleConfiguration(b.ctx, p+"-lifecycle", &s3.BucketLifecycleConfigurationArgs{
		Bucket: b.backupBucket.ID(),
		Rules:  s3.BucketLifecycleConfigurationRuleArray{lifecycleRule("expire-noncurrent-after-90d-and-current-after-365d", 365, 90, 7)},
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{versioning}))...)
	return err
}

// brokerDatabase is the store: its endpoint, master secret and name, security group and resource
// id, and what the bootstrap waits for besides its task.
type brokerDatabase struct {
	endpoint, masterSecretArn, securityGroup, resourceID pulumi.StringOutput
	masterUsername                                       string
	ready                                                []pulumi.Resource
	writer                                               pulumi.Resource
}

// resolveDatabase returns the server existingDatabase names, or makes one (newAurora).
func (b *brokerBuild) resolveDatabase() error {
	if e := b.args.ExistingDatabase; e != nil {
		b.db = brokerDatabase{
			endpoint: e.Endpoint.ToStringOutput(), masterSecretArn: e.MasterSecretArn.ToStringOutput(),
			securityGroup: e.SecurityGroupId.ToStringOutput(), resourceID: e.ClusterResourceId.ToStringOutput(),
			masterUsername: e.MasterUsername,
		}
		return nil
	}
	return b.newAurora()
}

// newAurora registers the store the broker runs on when the operator names none: <name>-aurora,
// Aurora PostgreSQL Serverless v2 behind its own group <name>-db-sg, which admits the broker's task
// alone, on the task's subnets (<name>-db-subnets); storage encrypted, IAM sign-in on, the master's
// password in a secret RDS manages under the agent secrets' key that only the bootstrap reads
// (<name>-database-master-secret-policy), seven days of backups and a final snapshot,
// deletion-protected and protected under deletionProtection; its writer with enhanced monitoring
// (<name>-aurora-writer, <name>-aurora-monitoring-role), and the alarm on its capacity.
func (b *brokerBuild) newAurora() error {
	s := b.s
	tags := b.tags("-db")
	group, err := ec2.NewSecurityGroup(b.ctx, s.logical("db-sg"), &ec2.SecurityGroupArgs{
		VpcId: b.vpcId, Description: pulumi.String(s.dbGroupDescription), Tags: tags,
	}, b.child...)
	if err != nil {
		return err
	}
	subnets, err := rds.NewSubnetGroup(b.ctx, s.logical("db-subnets"), &rds.SubnetGroupArgs{
		Name: pulumi.String(s.physical("db")), SubnetIds: b.subnetIds, Description: pulumi.String(s.name + " broker Aurora subnet group"), Tags: tags,
	}, b.child...)
	if err != nil {
		return err
	}
	args := &rds.ClusterArgs{
		ClusterIdentifier:        pulumi.String(s.base),
		Engine:                   pulumi.String("aurora-postgresql"),
		EngineMode:               pulumi.String("provisioned"),
		EngineVersion:            pulumi.String(brokerAuroraEngineVersion),
		DatabaseName:             pulumi.String(brokerDatabaseName),
		MasterUsername:           pulumi.String(brokerDatabaseMasterDefault),
		ManageMasterUserPassword: pulumi.Bool(true),
		MasterUserSecretKmsKeyId: b.key.Arn,
		DbSubnetGroupName:        subnets.Name,
		VpcSecurityGroupIds:      pulumi.StringArray{group.ID()},
		Serverlessv2ScalingConfiguration: rds.ClusterServerlessv2ScalingConfigurationArgs{
			MinCapacity: pulumi.Float64(0.5), MaxCapacity: pulumi.Float64(s.maxCapacity),
		},
		StorageEncrypted:                 pulumi.Bool(true),
		DeletionProtection:               pulumi.Bool(s.protect),
		SkipFinalSnapshot:                pulumi.Bool(s.disposable),
		BackupRetentionPeriod:            pulumi.Int(7),
		PreferredBackupWindow:            pulumi.String("03:00-04:00"),
		PreferredMaintenanceWindow:       pulumi.String("sun:04:00-sun:05:00"),
		CopyTagsToSnapshot:               pulumi.Bool(true),
		IamDatabaseAuthenticationEnabled: pulumi.Bool(true),
		ApplyImmediately:                 pulumi.Bool(false),
		Tags:                             tags,
	}
	if !s.disposable {
		args.FinalSnapshotIdentifier = pulumi.String(s.physical("final"))
	}
	if !s.storageAwsManagedKey {
		args.KmsKeyId = b.key.Arn
	}
	cluster, err := rds.NewCluster(b.ctx, s.logical("aurora"), args, withOpts(b.child, pulumi.Protect(s.protect))...)
	if err != nil {
		return err
	}
	monitoring, err := b.newBrokerRole("aurora-monitoring-role", brokerAuroraMonitoringRole, "", "monitoring.rds.amazonaws.com", "-db", b.args.PermissionsBoundaryArn, false)
	if err != nil {
		return err
	}
	attach, err := iam.NewRolePolicyAttachment(b.ctx, s.logical("aurora-monitoring-attach"), &iam.RolePolicyAttachmentArgs{
		Role: monitoring.Name, PolicyArn: pulumi.String("arn:aws:iam::aws:policy/service-role/AmazonRDSEnhancedMonitoringRole"),
	}, b.child...)
	if err != nil {
		return err
	}
	writer, err := rds.NewClusterInstance(b.ctx, s.logical("aurora-writer"), &rds.ClusterInstanceArgs{
		ClusterIdentifier:                  cluster.ID(),
		Identifier:                         pulumi.String(s.physical("writer")),
		InstanceClass:                      pulumi.String("db.serverless"),
		Engine:                             rds.EngineTypeAuroraPostgresql,
		EngineVersion:                      pulumi.String(brokerAuroraEngineVersion),
		AutoMinorVersionUpgrade:            pulumi.Bool(false),
		PubliclyAccessible:                 pulumi.Bool(false),
		PerformanceInsightsEnabled:         pulumi.Bool(true),
		PerformanceInsightsRetentionPeriod: pulumi.Int(7),
		MonitoringInterval:                 pulumi.Int(60),
		MonitoringRoleArn:                  monitoring.Arn,
		Tags:                               tags,
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{attach}), pulumi.DeleteBeforeReplace(true))...)
	if err != nil {
		return err
	}
	master := cluster.MasterUserSecrets.Index(pulumi.Int(0)).SecretArn().Elem()
	policy, err := secretsmanager.NewSecretPolicy(b.ctx, s.logical("database-master-secret-policy"), &secretsmanager.SecretPolicyArgs{
		SecretArn: master, Policy: b.policy(func(id brokerIDs, _ []string) string { return b.masterSecretPolicy(id) }),
	}, b.child...)
	if err != nil {
		return err
	}
	if err := b.alarmOn("aurora-"+s.name+"-acu-saturated", "aurora-"+s.name, &cloudwatch.MetricAlarmArgs{
		AlarmDescription: pulumi.String("Aurora cluster '" + s.name + "' ACUUtilization >= 90% for 3 of 4 x 15-min periods: it is at its Serverless v2 MaxCapacity and every query is queueing behind the ceiling. Read Performance Insights (top SQL by db.load) for the cluster and fix the statement at its source; raise MaxCapacity through the cluster's stack config only when the load is genuine. Runbook: docs/architecture/infrastructure.md, 'Cluster at ACU ceiling'."),
		Namespace:        pulumi.String("AWS/RDS"), MetricName: pulumi.String("ACUUtilization"),
		Dimensions: pulumi.StringMap{"DBClusterIdentifier": cluster.ClusterIdentifier},
		Statistic:  pulumi.String("Average"), Period: pulumi.Int(900), EvaluationPeriods: pulumi.Int(4), DatapointsToAlarm: pulumi.Int(3),
		Threshold: pulumi.Float64(90), ComparisonOperator: pulumi.String("GreaterThanOrEqualToThreshold"), TreatMissingData: pulumi.String("breaching"),
	}, false); err != nil {
		return err
	}
	b.db = brokerDatabase{
		endpoint: cluster.Endpoint, masterSecretArn: master, securityGroup: group.ID().ToStringOutput(),
		resourceID: cluster.ClusterResourceId, masterUsername: brokerDatabaseMasterDefault,
		ready: []pulumi.Resource{writer, policy}, writer: writer,
	}
	return nil
}

// brokerBootstrapScript writes region's CA bundle and runs sql as the master, verifying the server.
func brokerBootstrapScript(bundle, master, sql string) string {
	return strings.Join([]string{
		"set -eu",
		"cat > " + rdsCABundleFile + " <<'PEM'",
		bundle,
		"PEM",
		`psql -v ON_ERROR_STOP=1 "host=$AGENT_SECRETS_DB_HOST port=5432 dbname=` + brokerDatabaseName + " user=" + master +
			" sslmode=verify-full sslrootcert=" + rdsCABundleFile + `" <<'SQL'`,
		strings.TrimRight(sql, "\n"),
		"SQL",
	}, "\n")
}

// newBootstrap registers the one-shot bootstrap: its execution role, which alone reads the master
// secret, the task that runs bootstrapSql as the master over verified TLS, and
// <name>-db-bootstrap, which runs it whenever its task, the store or the SQL changes.
func (b *brokerBuild) newBootstrap() error {
	s := b.s
	role, err := b.newBrokerRole("db-bootstrap-execution-role", brokerBootstrapRole, s.iamPath, "ecs-tasks.amazonaws.com", "-db", b.args.PermissionsBoundaryArn, true)
	if err != nil {
		return err
	}
	attach, err := b.attachExecutionPolicy("db-bootstrap-execution-policy", role)
	if err != nil {
		return err
	}
	read, err := b.inlinePolicy("db-bootstrap-execution-secret-read", role,
		b.db.masterSecretArn.ApplyT(func(arn string) string { return secretReadPolicy(arn) }).(pulumi.StringOutput))
	if err != nil {
		return err
	}
	logs, err := b.logGroup("db-bootstrap-log-group", s.physical("db-bootstrap"), 30, "-db")
	if err != nil {
		return err
	}
	container := s.logical("db-bootstrap")
	definitions := pulumi.All(logs.Name, b.db.endpoint, b.db.masterSecretArn, b.region).ApplyT(func(v []any) (string, error) {
		bundle, err := regionCABundle(secretsBrokerType, v[3].(string))
		if err != nil {
			return "", err
		}
		return core.PyJSON([]core.Object{{
			{Key: "name", Value: container},
			{Key: "image", Value: brokerPostgresImage},
			{Key: "essential", Value: true},
			{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
			{Key: "command", Value: []string{brokerBootstrapScript(bundle, b.db.masterUsername, s.bootstrapSQL)}},
			{Key: "environment", Value: []core.Object{environment("AGENT_SECRETS_DB_HOST", v[1].(string))}},
			{Key: "secrets", Value: []core.Object{secretFrom("PGPASSWORD", v[2].(string)+":password::")}},
			{Key: "logConfiguration", Value: awslogs(v[0].(string), v[3].(string), container)},
		}}, core.PyJSONOptions{}), nil
	}).(pulumi.StringOutput)
	task, err := ecs.NewTaskDefinition(b.ctx, s.logical("db-bootstrap-task"), &ecs.TaskDefinitionArgs{
		Family: pulumi.String(s.physical("db-bootstrap")), Cpu: pulumi.String("256"), Memory: pulumi.String("512"),
		NetworkMode: pulumi.String("awsvpc"), RequiresCompatibilities: pulumi.StringArray{pulumi.String("FARGATE")},
		ExecutionRoleArn: role.Arn, ContainerDefinitions: definitions, Tags: b.tags("-db"),
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{attach, read}))...)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(s.bootstrapSQL))
	b.bootstrap, err = newRunOnce(b.ctx, s.logical("db-bootstrap"), b.place(), task, logs, onceTask{containerName: container}, "15m",
		pulumi.Array{task.Arn, b.db.endpoint, pulumi.String(hex.EncodeToString(sum[:]))},
		withOpts(b.child, pulumi.DependsOn(append(append([]pulumi.Resource{task}, b.db.ready...), b.key)))...)
	return err
}
