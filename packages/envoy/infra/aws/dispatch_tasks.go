package aws

import (
	"cmp"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ecs"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// The images Dispatch's helper containers run besides Dispatch's own: the AWS CLI every container
// that calls AWS runs, and the Postgres client the nightly dump runs, both by digest so nothing that
// reads the whole database moves under it.
const (
	awsCliImage       = "public.ecr.aws/aws-cli/aws-cli@sha256:bdb0dd07c54dfc7fe6526387dcf23eaab269875a20d647ae4de8196ea04d6bd4"
	postgresDumpImage = "postgres:16.11-alpine@sha256:4327b9fd295502f326f44153a1045a7170ddbfffed1c3829798328556cfd09e2"
	// defaultWebDist is the web app folder the asset copy reads when webDist is unset: the one the
	// image serves by default.
	defaultWebDist = "/srv/dispatch-web"
	// backupKeyPrefix is the key prefix of every dump in the backup bucket.
	backupKeyPrefix = "dispatch"
	// backupWaitMinutes is how long the backup's first run waits for its task; the Command's timeout
	// is ten minutes more.
	backupWaitMinutes = 30
)

// fargateDefinition registers <name>-<part>, the Fargate task definition t with volumes, after
// waits.
func (b *dispatchBuild) fargateDefinition(part string, t fargateTask, volumes ecs.TaskDefinitionVolumeArray,
	waits []pulumi.Resource, extra ...pulumi.ResourceOption,
) (*ecs.TaskDefinition, error) {
	args := t.args()
	if len(volumes) > 0 {
		args.Volumes = volumes
	}
	return ecs.NewTaskDefinition(b.ctx, b.s.logical(part), args,
		withOpts(b.child, append([]pulumi.ResourceOption{pulumi.DependsOn(waits)}, extra...)...)...)
}

// databaseURLSecret is a container's DATABASE_URL, the database_url field of the credentials.
func databaseURLSecret(credentials string) []core.Object {
	return []core.Object{secretFrom("DATABASE_URL", credentials+":database_url::")}
}

// databaseClientScript installs the endpoint's RDS roots for the plain postgres images.
func (b *dispatchBuild) databaseClientScript(host, script string) (string, error) {
	region := rdsHostRegion(host)
	if b.args.DatabaseTls == "require" || region == "" {
		return script, nil
	}
	bundle, err := regionCABundle(dispatchType, region)
	if err != nil {
		return "", err
	}
	return "mkdir -p /etc/ssl/rds\ncat > /etc/ssl/rds/global-bundle.pem <<'PEM'\n" + bundle + "\nPEM\n" + script, nil
}

// databaseScriptHost is unneeded when the operator disables verification.
func (b *dispatchBuild) databaseScriptHost() pulumi.StringInput {
	if b.args.DatabaseTls == "require" {
		return pulumi.String("")
	}
	return b.db.endpoint
}

// operatorTask registers the execution role's policies, the task role's inline policy and the log
// group of a task the operator runs by hand: <name>-<part>-execution-policy,
// <name>-<part>-execution-secrets-read (the credentials) and <name>-<part>-<taskPolicy>.
func (b *dispatchBuild) operatorTask(part, taskPolicy string, execution, task *iam.Role, taskDocument pulumi.StringOutput,
	tagService string,
) (*cloudwatch.LogGroup, []pulumi.Resource, error) {
	attachment, err := b.attachExecutionPolicy(part+"-execution-policy", execution)
	if err != nil {
		return nil, nil, err
	}
	read, err := b.inlinePolicy(part+"-execution-secrets-read", execution,
		b.credentials.Arn.ApplyT(func(arn string) string { return secretReadPolicy(arn) }).(pulumi.StringOutput))
	if err != nil {
		return nil, nil, err
	}
	policy, err := b.inlinePolicy(part+"-"+taskPolicy, task, taskDocument)
	if err != nil {
		return nil, nil, err
	}
	logs, err := b.logGroup(part+"-log-group", b.s.physical(part), 14, tagService)
	if err != nil {
		return nil, nil, err
	}
	return logs, []pulumi.Resource{attachment, read, policy}, nil
}

// newRestore registers the restore the operator runs by hand: <name>-restore-task, which fetches a
// dump from the migration bucket and replaces the database with it, refusing while any other
// client is connected.
func (b *dispatchBuild) newRestore() error {
	task, err := b.newTaskRole(dispatchRestoreTaskRole, "-restore")
	if err != nil {
		return err
	}
	logs, waits, err := b.operatorTask("restore", "task-read-migration", b.roles.restore, task,
		b.migration.Arn.ApplyT(func(arn string) string {
			return policyDocument(allow([]string{"s3:GetObject"}, arn+"/*"))
		}).(pulumi.StringOutput), "-restore")
	if err != nil {
		return err
	}
	container := b.s.logical("restore")
	definitions := pulumi.All(logs.Name, b.credentials.Arn, b.region, b.databaseScriptHost()).ApplyT(func(v []any) (string, error) {
		script, err := b.databaseClientScript(v[3].(string), restoreScript)
		if err != nil {
			return "", err
		}
		return core.PyJSON([]core.Object{{
			{Key: "name", Value: container},
			{Key: "image", Value: postgresImage},
			{Key: "essential", Value: true},
			{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
			{Key: "command", Value: []string{script}},
			{Key: "secrets", Value: databaseURLSecret(v[1].(string))},
			{Key: "logConfiguration", Value: awslogs(v[0].(string), v[2].(string), container)},
		}}, core.PyJSONOptions{EnsureASCII: true}), nil
	}).(pulumi.StringOutput)
	b.restoreLogs = logs
	b.restoreTask, err = b.fargateDefinition("restore-task", fargateTask{
		family: b.s.physical("restore"), cpu: "256", memory: "512", executionRoleArn: b.roles.restore.Arn, taskRoleArn: task.Arn,
		containerDefinitions: definitions, tags: b.tags("-restore"),
	}, nil, waits)
	return err
}

// newBackfill registers the files backfill the operator runs by hand: <name>-backfill-files-task,
// envoy-dispatch's backfill-files, which moves each uploaded file's bytes from its row to the files
// bucket.
func (b *dispatchBuild) newBackfill() error {
	task, err := b.newTaskRole(dispatchBackfillTaskRole, "-files")
	if err != nil {
		return err
	}
	logs, waits, err := b.operatorTask("backfill-files", "task-files", b.roles.backfill, task, b.filesPolicy(), "-files")
	if err != nil {
		return err
	}
	container := b.s.logical("backfill-files")
	definitions := pulumi.All(b.files.Bucket, logs.Name, b.credentials.Arn, b.region).ApplyT(func(v []any) string {
		return core.PyJSON([]core.Object{{
			{Key: "name", Value: container},
			{Key: "image", Value: b.args.Image},
			{Key: "essential", Value: true},
			{Key: "entryPoint", Value: []string{"/usr/local/bin/envoy-dispatch"}},
			{Key: "command", Value: []string{"backfill-files"}},
			{Key: "environment", Value: []core.Object{
				environment("HOME", "/home/envoy"), environment("DISPATCH_FILE_STORE_BUCKET", v[0].(string)),
			}},
			{Key: "secrets", Value: databaseURLSecret(v[2].(string))},
			{Key: "logConfiguration", Value: awslogs(v[1].(string), v[3].(string), container)},
		}}, core.PyJSONOptions{EnsureASCII: true})
	}).(pulumi.StringOutput)
	b.backfillLogs = logs
	b.backfillTask, err = b.fargateDefinition("backfill-files-task", fargateTask{
		family: b.s.physical("backfill-files"), cpu: "256", memory: "512", executionRoleArn: b.roles.backfill.Arn, taskRoleArn: task.Arn,
		containerDefinitions: definitions, tags: b.tags("-files"),
	}, nil, waits)
	return err
}

// filesPolicy lets a role list the files bucket and read and write files/*.
func (b *dispatchBuild) filesPolicy() pulumi.StringOutput {
	return b.files.Arn.ApplyT(func(arn string) string {
		return policyDocument(allow("s3:ListBucket", arn), allow([]string{"s3:GetObject", "s3:PutObject"}, arn+"/files/*"))
	}).(pulumi.StringOutput)
}

// newAssetCopy registers the copy of the served web app's assets into the assets bucket, which
// keeps them for tabs a rollout left on an older build: <name>-asset-copy-task, whose first
// container copies them out of Dispatch's image onto a shared volume and whose second uploads
// them, and <name>-asset-copy-first-run, which runs it on every change of the task definition.
func (b *dispatchBuild) newAssetCopy() error {
	s := b.s
	execution, err := b.newTaskRole(dispatchAssetExecutionRole, "-assets")
	if err != nil {
		return err
	}
	attachment, err := b.attachExecutionPolicy("asset-copy-execution-policy", execution)
	if err != nil {
		return err
	}
	task, err := b.newTaskRole(dispatchAssetTaskRole, "-assets")
	if err != nil {
		return err
	}
	write, err := b.inlinePolicy("asset-copy-task-write", task, b.assets.Arn.ApplyT(func(arn string) string {
		return policyDocument(allow("s3:PutObject", arn+"/assets/*"))
	}).(pulumi.StringOutput))
	if err != nil {
		return err
	}
	logs, err := b.logGroup("asset-copy-log-group", s.physical("asset-copy"), 14, "-assets")
	if err != nil {
		return err
	}
	source, copier, volume := s.logical("asset-source"), s.logical("asset-copy"), s.logical("assets")
	definitions := pulumi.All(b.assets.Bucket, logs.Name, b.region).ApplyT(func(v []any) string {
		bucket, group, region := v[0].(string), v[1].(string), v[2].(string)
		return core.PyJSON([]core.Object{
			{
				{Key: "name", Value: source},
				{Key: "image", Value: b.args.Image},
				{Key: "essential", Value: false},
				{Key: "user", Value: "0"},
				{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
				{Key: "command", Value: []string{"cp -a " + cmp.Or(b.args.WebDist, defaultWebDist) + "/assets/. /assets"}},
				{Key: "mountPoints", Value: []core.Object{mountAt(volume, "/assets", false)}},
				{Key: "logConfiguration", Value: awslogs(group, region, source)},
			},
			{
				{Key: "name", Value: copier},
				{Key: "image", Value: awsCliImage},
				{Key: "essential", Value: true},
				{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
				{Key: "command", Value: []string{"set -eu\naws s3 cp --recursive /assets \"s3://" + bucket + "/assets\" --no-progress\n"}},
				{Key: "dependsOn", Value: []core.Object{{{Key: "containerName", Value: source}, {Key: "condition", Value: "SUCCESS"}}}},
				{Key: "mountPoints", Value: []core.Object{mountAt(volume, "/assets", true)}},
				{Key: "logConfiguration", Value: awslogs(group, region, copier)},
			},
		}, core.PyJSONOptions{EnsureASCII: true})
	}).(pulumi.StringOutput)
	copyTask, err := b.fargateDefinition("asset-copy-task", fargateTask{
		family: s.physical("asset-copy"), cpu: "256", memory: "512", executionRoleArn: execution.Arn, taskRoleArn: task.Arn,
		containerDefinitions: definitions, tags: b.tags("-assets"),
	}, scratchVolumes(volume), []pulumi.Resource{attachment, write})
	if err != nil {
		return err
	}
	b.assetCopy, err = b.runOnce("asset-copy-first-run", copyTask, logs,
		onceTask{containerName: copier, exitContainer: copier, otherContainers: []string{source}}, "15m",
		pulumi.Array{copyTask.Arn}, pulumi.DependsOn([]pulumi.Resource{copyTask}))
	return err
}

// newBackup registers the nightly dump: <name>-backup-task, whose first container dumps the database
// onto a shared volume and whose second uploads the dump to the backup bucket and publishes its size;
// its schedule and the role it starts the task as; <name>-backup-first-run, which proves the task
// inside the apply, after the service has migrated the database; and the alarm that pages when a
// UTC day passes with no dump.
func (b *dispatchBuild) newBackup() error {
	s := b.s
	attachment, err := b.attachExecutionPolicy("backup-execution-policy", b.roles.backup)
	if err != nil {
		return err
	}
	read, err := b.inlinePolicy("backup-execution-secrets-read", b.roles.backup,
		b.credentials.Arn.ApplyT(func(arn string) string { return secretReadPolicy(arn) }).(pulumi.StringOutput))
	if err != nil {
		return err
	}
	task, err := b.newTaskRole(dispatchBackupTaskRole, "-backup")
	if err != nil {
		return err
	}
	write, err := b.inlinePolicy("backup-task-write-dumps", task,
		pulumi.All(b.backupBucket.Arn, b.backupKey.Arn, b.region).ApplyT(func(v []any) string {
			bucket, key, region := v[0].(string), v[1].(string), v[2].(string)
			condition := func(k, v string) core.Object {
				return core.Object{{Key: "StringEquals", Value: core.Object{{Key: k, Value: v}}}}
			}
			return policyDocument(
				core.Object{{Key: "Sid", Value: "PutDispatchDumps"}, {Key: "Effect", Value: "Allow"},
					{Key: "Action", Value: "s3:PutObject"}, {Key: "Resource", Value: bucket + "/" + backupKeyPrefix + "/*"}},
				core.Object{{Key: "Sid", Value: "UseDispatchBackupKmsKeyViaS3Only"}, {Key: "Effect", Value: "Allow"},
					{Key: "Action", Value: []string{"kms:GenerateDataKey", "kms:Encrypt", "kms:Decrypt", "kms:DescribeKey"}},
					{Key: "Resource", Value: key}, {Key: "Condition", Value: condition("kms:ViaService", "s3."+region+".amazonaws.com")}},
				core.Object{{Key: "Sid", Value: "PublishDumpBytes"}, {Key: "Effect", Value: "Allow"},
					{Key: "Action", Value: "cloudwatch:PutMetricData"}, {Key: "Resource", Value: "*"},
					{Key: "Condition", Value: condition("cloudwatch:namespace", s.backupMetricNamespace)}},
			)
		}).(pulumi.StringOutput))
	if err != nil {
		return err
	}
	logs, err := b.logGroup("backup-log-group", s.physical("backup"), 30, "-backup")
	if err != nil {
		return err
	}
	dump, upload, volume := s.logical("backup-dump"), s.logical("backup"), s.logical("backup-dump")
	environmentName := s.environment(b.args)
	definitions := pulumi.All(logs.Name, b.credentials.Arn, b.backupBucket.Bucket, b.region, b.databaseScriptHost()).ApplyT(func(v []any) (string, error) {
		group, region := v[0].(string), v[3].(string)
		script, err := b.databaseClientScript(v[4].(string), backupDumpScript)
		if err != nil {
			return "", err
		}
		return core.PyJSON([]core.Object{
			{
				{Key: "name", Value: dump},
				{Key: "image", Value: postgresDumpImage},
				{Key: "essential", Value: false},
				{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
				{Key: "command", Value: []string{script}},
				{Key: "environment", Value: []core.Object{environment("DISPATCH_BACKUP_DUMP_DIR", "/dump")}},
				{Key: "secrets", Value: databaseURLSecret(v[1].(string))},
				{Key: "mountPoints", Value: []core.Object{mountAt(volume, "/dump", false)}},
				{Key: "logConfiguration", Value: awslogs(group, region, dump)},
			},
			{
				{Key: "name", Value: upload},
				{Key: "image", Value: awsCliImage},
				{Key: "essential", Value: true},
				{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
				{Key: "command", Value: []string{backupUploadScript}},
				{Key: "dependsOn", Value: []core.Object{{{Key: "containerName", Value: dump}, {Key: "condition", Value: "SUCCESS"}}}},
				{Key: "environment", Value: []core.Object{
					environment("DISPATCH_BACKUP_BUCKET", v[2].(string)),
					environment("DISPATCH_BACKUP_PREFIX", backupKeyPrefix),
					environment("DISPATCH_BACKUP_METRIC_NAMESPACE", s.backupMetricNamespace),
					environment("DISPATCH_ENV", environmentName),
					environment("DISPATCH_BACKUP_DUMP_DIR", "/dump"),
				}},
				{Key: "mountPoints", Value: []core.Object{mountAt(volume, "/dump", true)}},
				{Key: "logConfiguration", Value: awslogs(group, region, upload)},
			},
		}, core.PyJSONOptions{EnsureASCII: true}), nil
	}).(pulumi.StringOutput)
	b.backupLogs = logs
	b.backupTask, err = b.fargateDefinition("backup-task", fargateTask{
		family: s.physical("backup"), cpu: "256", memory: "1024", executionRoleArn: b.roles.backup.Arn, taskRoleArn: task.Arn,
		containerDefinitions: definitions, tags: b.tags("-backup"),
	}, scratchVolumes(volume), []pulumi.Resource{attachment, read, write})
	if err != nil {
		return err
	}

	// The schedule's role may run the backup's own task definition on the cluster and pass its two
	// roles, and nothing else: with scheduleRoleBoundary, a boundary of exactly that.
	document := pulumi.All(b.cluster, b.backupTask.ArnWithoutRevision, task.Arn, b.roles.backup.Arn).ApplyT(func(v []any) string {
		return policyDocument(
			core.Object{{Key: "Effect", Value: "Allow"}, {Key: "Action", Value: []string{"ecs:RunTask"}},
				{Key: "Resource", Value: v[1].(string) + ":*"},
				{Key: "Condition", Value: core.Object{{Key: "ArnEquals", Value: core.Object{{Key: "ecs:cluster", Value: v[0].(string)}}}}}},
			core.Object{{Key: "Effect", Value: "Allow"}, {Key: "Action", Value: []string{"iam:PassRole"}},
				{Key: "Resource", Value: []string{v[2].(string), v[3].(string)}}},
		)
	}).(pulumi.StringOutput)
	boundary := b.args.PermissionsBoundaryArn
	if s.scheduleBoundary {
		policy, err := iam.NewPolicy(b.ctx, s.logical("backup-schedule-boundary"), &iam.PolicyArgs{
			Path:        pulumi.String(s.iamPath),
			Description: pulumi.String(s.scheduleBoundaryDescription),
			Policy:      document,
			Tags:        b.tags("-backup"),
		}, b.child...)
		if err != nil {
			return err
		}
		boundary = policy.Arn
	}
	scheduleRole, err := b.newRole(dispatchBackupScheduleRole, "events.amazonaws.com", "-backup", boundary)
	if err != nil {
		return err
	}
	runTask, err := b.inlinePolicy("backup-schedule-run-task", scheduleRole, document)
	if err != nil {
		return err
	}
	rule, err := cloudwatch.NewEventRule(b.ctx, s.logical("backup-schedule"), &cloudwatch.EventRuleArgs{
		Name:               pulumi.String(s.physical("backup-schedule")),
		Description:        pulumi.String("Nightly pg_dump of the Aurora dispatch database to the Dispatch backup bucket."),
		ScheduleExpression: pulumi.String(s.schedule),
		Tags:               b.tags("-backup"),
	}, b.child...)
	if err != nil {
		return err
	}
	if _, err := cloudwatch.NewEventTarget(b.ctx, s.logical("backup-target"), &cloudwatch.EventTargetArgs{
		Rule: rule.Name, Arn: b.cluster, RoleArn: scheduleRole.Arn,
		EcsTarget: cloudwatch.EventTargetEcsTargetArgs{
			TaskDefinitionArn: b.backupTask.Arn, LaunchType: pulumi.String("FARGATE"), TaskCount: pulumi.Int(1),
			NetworkConfiguration: cloudwatch.EventTargetEcsTargetNetworkConfigurationArgs{
				Subnets: b.subnetIds, SecurityGroups: pulumi.StringArray{b.taskGroup}, AssignPublicIp: pulumi.Bool(false),
			},
		},
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{runTask}))...); err != nil {
		return err
	}
	firstRun, err := b.runOnce("backup-first-run", b.backupTask, logs,
		onceTask{containerName: upload, exitContainer: upload, otherContainers: []string{dump}, waitMinutes: backupWaitMinutes},
		"40m", pulumi.Array{b.backupTask.Arn},
		pulumi.DependsOn(append([]pulumi.Resource{b.backupTask, b.census, b.service}, b.secretPolicies...)), b.keptPolicies())
	if err != nil {
		return err
	}
	b.backupAlarm, err = cloudwatch.NewMetricAlarm(b.ctx, s.logical("backup-dump-absent"), &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(s.physical("backup-dump-absent")),
		AlarmDescription: pulumi.String("No non-empty Dispatch database dump was uploaded in the last UTC day; check the " +
			s.physical("backup-schedule") + " EventBridge rule and the /ecs/" + s.physical("backup") + " task logs."),
		Namespace:          pulumi.String(s.backupMetricNamespace),
		MetricName:         pulumi.String("DumpBytes"),
		Dimensions:         pulumi.StringMap{"Environment": pulumi.String(environmentName)},
		Statistic:          pulumi.String("Sum"),
		Period:             pulumi.Int(86400),
		EvaluationPeriods:  pulumi.Int(1),
		Threshold:          pulumi.Float64(1),
		ComparisonOperator: pulumi.String("LessThanThreshold"),
		TreatMissingData:   pulumi.String("breaching"),
		AlarmActions:       pulumi.Array{b.alarmTopic},
		OkActions:          pulumi.Array{b.alarmTopic},
		Tags:               b.tags("-backup"),
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{firstRun}))...)
	return err
}

// environment is the Environment dimension of the backup's metric and the upload's DISPATCH_ENV:
// the input of that name, or <namePrefix><name>.
func (s dispatchSettings) environment(args *DispatchArgs) string {
	return cmp.Or(args.Environment, s.base)
}

// scratchVolumes are task volumes of names on the task's own storage.
func scratchVolumes(names ...string) ecs.TaskDefinitionVolumeArray {
	volumes := ecs.TaskDefinitionVolumeArray{}
	for _, name := range names {
		volumes = append(volumes, ecs.TaskDefinitionVolumeArgs{Name: pulumi.String(name)})
	}
	return volumes
}
