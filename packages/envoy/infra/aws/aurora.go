package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/rds"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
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
		VpcId: b.network.vpcId, Description: pulumi.String("The database of Dispatch " + s.base), Tags: tags,
	}, b.child...)
	if err != nil {
		return databaseServer{}, err
	}
	subnets, err := rds.NewSubnetGroup(b.ctx, s.logical("db-subnets"), &rds.SubnetGroupArgs{
		Name: pulumi.String(s.physical("db")), SubnetIds: pulumi.StringArray(b.network.subnets), Tags: tags,
	}, b.child...)
	if err != nil {
		return databaseServer{}, err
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
	// The bootstrap connects once the writer exists.
	endpoint := pulumi.All(cluster.Endpoint, writer.ID()).ApplyT(func(v []any) string { return v[0].(string) }).(pulumi.StringOutput)
	return databaseServer{
		endpoint:        endpoint,
		masterValueFrom: pulumi.Sprintf("%s:password::", secret),
		masterSecretArn: secret,
		masterUsername:  auroraMasterUsername,
		securityGroup:   group.ID().ToStringOutput(),
		connectRoles:    pulumi.StringArray{}.ToStringArrayOutput(),
	}, nil
}
