package aws

import (
	"slices"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/kms"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/rds"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/secretsmanager"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const auroraEngineVersion = "17.12"

const auroraMasterUsername = "dispatch_admin"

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
	ids := b.ids
	readers := func(id brokerIDs) []string {
		return id.rolePatterns(s.iamPath, s.physical(dispatchBootstrapExecutionRole))
	}
	var masterKey *kms.Key
	var bootstrapKeyPolicy *iam.RolePolicy
	if mode == "" || mode == "key-and-policy" {
		policy := ids.ApplyT(func(value any) string {
			id := value.(brokerIDs)
			via := core.Object{{Key: "kms:CallerAccount", Value: id.account}, {Key: "kms:ViaService", Value: "secretsmanager." + id.region + ".amazonaws.com"}}
			rotation := id.rdsRotation()
			grants := append([]core.Object{{
				{Key: "Sid", Value: "BootstrapDecryptViaSecretsManager"}, {Key: "Effect", Value: "Allow"},
				{Key: "Principal", Value: core.Object{{Key: "AWS", Value: "arn:aws:iam::" + id.account + ":root"}}},
				{Key: "Action", Value: []string{"kms:Decrypt", "kms:DescribeKey"}}, {Key: "Resource", Value: "*"},
				{Key: "Condition", Value: append(core.Object{{Key: "StringEquals", Value: via}}, arnCondition("ArnLike", readers(id))...)},
			}}, managedSecretGrants(id)...)
			return keyPolicy(id, s.base+"-database-master-key-policy", grants, append(readers(id), rotation...), nil, "")
		}).(pulumi.StringOutput)
		window := keyDeletionWindow(s.disposable)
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
		EngineVersion:            pulumi.String(s.databaseEngineVersion),
		AllowMajorVersionUpgrade: pulumi.Bool(true),
		ApplyImmediately:         pulumi.Bool(true),
		MasterUsername:           pulumi.String(auroraMasterUsername),
		ManageMasterUserPassword: pulumi.Bool(true),
		DbSubnetGroupName:        subnets.Name,
		VpcSecurityGroupIds:      pulumi.StringArray{group.ID()},
		Serverlessv2ScalingConfiguration: rds.ClusterServerlessv2ScalingConfigurationArgs{
			MinCapacity: pulumi.Float64(s.minCapacity), MaxCapacity: pulumi.Float64(s.maxCapacity),
		},
		StorageEncrypted:      pulumi.Bool(true),
		DeletionProtection:    pulumi.Bool(s.protect),
		BackupRetentionPeriod: pulumi.Int(14),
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
	writer, err := b.newAuroraInstance(cluster, "db-writer", nil, nil)
	if err != nil {
		return databaseServer{}, err
	}
	if b.args.DatabaseStandby {
		zone := b.auroraStandbyZone(writer.AvailabilityZone, cluster.AvailabilityZones)
		if _, err := b.newAuroraInstance(cluster, "db-standby", zone, pulumi.Int(1)); err != nil {
			return databaseServer{}, err
		}
	}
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
	}, nil
}

func (b *dispatchBuild) newAuroraInstance(cluster *rds.Cluster, part string, zone pulumi.StringPtrInput, tier pulumi.IntPtrInput) (*rds.ClusterInstance, error) {
	s := b.s
	tags := b.tags("-db")
	instance, err := rds.NewClusterInstance(b.ctx, s.logical(part), &rds.ClusterInstanceArgs{
		ClusterIdentifier:                  cluster.ID(),
		Identifier:                         pulumi.String(s.physical(part)),
		InstanceClass:                      pulumi.String("db.serverless"),
		Engine:                             rds.EngineTypeAuroraPostgresql,
		EngineVersion:                      pulumi.String(s.databaseEngineVersion),
		AvailabilityZone:                   zone,
		PromotionTier:                      tier,
		AutoMinorVersionUpgrade:            pulumi.Bool(false),
		PerformanceInsightsEnabled:         pulumi.Bool(true),
		PerformanceInsightsRetentionPeriod: pulumi.Int(7),
		PubliclyAccessible:                 pulumi.Bool(false),
		Tags:                               tags,
	}, withOpts(b.child, pulumi.DeleteBeforeReplace(true))...)
	if err != nil {
		return nil, err
	}
	_, err = cloudwatch.NewMetricAlarm(b.ctx, s.logical(part+"-acu-saturated"), &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(s.physical(part + "-acu-saturated")),
		AlarmDescription: pulumi.String("Dispatch Aurora instance at or above 90% of its capacity for 3 of 4 15-minute periods. " +
			"Check the instance's top SQL by database load in Performance Insights before raising databaseMaxCapacity."),
		Namespace:          pulumi.String("AWS/RDS"),
		MetricName:         pulumi.String("ACUUtilization"),
		Dimensions:         pulumi.StringMap{"DBInstanceIdentifier": instance.Identifier},
		Statistic:          pulumi.String("Average"),
		Period:             pulumi.Int(900),
		EvaluationPeriods:  pulumi.Int(4),
		DatapointsToAlarm:  pulumi.Int(3),
		Threshold:          pulumi.Float64(90),
		ComparisonOperator: pulumi.String("GreaterThanOrEqualToThreshold"),
		TreatMissingData:   pulumi.String("missing"),
		AlarmActions:       pulumi.Array{b.alarmTopic},
		OkActions:          pulumi.Array{b.alarmTopic},
		Tags:               tags,
	}, b.child...)
	return instance, err
}

func (b *dispatchBuild) auroraStandbyZone(firstInstanceZone pulumi.StringOutput, clusterZones pulumi.StringArrayOutput) pulumi.StringPtrOutput {
	zones := []any{firstInstanceZone, clusterZones}
	for _, subnet := range b.network.subnets {
		zones = append(zones, ec2.LookupSubnetOutput(b.ctx, ec2.LookupSubnetOutputArgs{
			Id: subnet.ToStringOutput().ToStringPtrOutput(),
		}, b.invoke).AvailabilityZone())
	}
	return pulumi.All(zones...).ApplyT(func(values []any) (string, error) {
		first, eligible := values[0].(string), values[1].([]string)
		if first == "" {
			return "", core.InputErrorf("databaseStandby", "could not determine the first Aurora instance's Availability Zone")
		}
		var standby string
		for _, value := range values[2:] {
			zone := value.(string)
			if zone != first && slices.Contains(eligible, zone) && (standby == "" || zone < standby) {
				standby = zone
			}
		}
		if standby == "" {
			return "", core.InputErrorf("databaseStandby", "databaseStandby needs an eligible cluster subnet outside Availability Zone %s", first)
		}
		return standby, nil
	}).(pulumi.StringOutput).ToStringPtrOutput()
}
