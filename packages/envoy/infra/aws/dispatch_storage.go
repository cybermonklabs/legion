package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/kms"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/s3"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

func (b *dispatchBuild) newBuckets() error {
	s := b.s
	var err error
	if b.files, err = newPrivateBucket(b.ctx, s.logical("files-bucket"), s.logical("files"), privateBucket{
		physical: b.bucketName("files"), forceDestroy: s.disposable, tags: b.tags("-files"),
		bucketOpts: []pulumi.ResourceOption{pulumi.Protect(s.protect)},
	}, true, nil, b.child); err != nil {
		return err
	}
	filesVersioning, err := s3.NewBucketVersioningV2(b.ctx, s.logical("files-versioning"), &s3.BucketVersioningV2Args{
		Bucket: b.files.ID(), VersioningConfiguration: s3.BucketVersioningV2VersioningConfigurationArgs{Status: pulumi.String("Enabled")},
	}, b.child...)
	if err != nil {
		return err
	}
	if _, err := s3.NewBucketLifecycleConfiguration(b.ctx, s.logical("files-lifecycle"), &s3.BucketLifecycleConfigurationArgs{
		Bucket: b.files.ID(),
		Rules:  s3.BucketLifecycleConfigurationRuleArray{lifecycleRule("abort-incomplete-multipart-uploads-after-1d", 0, 0, 1)},
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{filesVersioning}))...); err != nil {
		return err
	}

	if b.assets, err = newPrivateBucket(b.ctx, s.logical("asset-store-bucket"), s.logical("asset-store"), privateBucket{
		physical: b.bucketName("assets"), forceDestroy: true, tags: b.tags("-assets"),
	}, true, nil, b.child); err != nil {
		return err
	}
	if _, err := s3.NewBucketLifecycleConfiguration(b.ctx, s.logical("asset-store-lifecycle"), &s3.BucketLifecycleConfigurationArgs{
		Bucket: b.assets.ID(), Rules: s3.BucketLifecycleConfigurationRuleArray{lifecycleRule("expire-assets-after-30d", 30, 0, 0)},
	}, b.child...); err != nil {
		return err
	}

	migration := s.logical("migration-bucket")
	if b.migration, err = newPrivateBucket(b.ctx, migration, migration, privateBucket{
		physical: b.bucketName("migration"), forceDestroy: s.disposable, tags: b.tags("-restore"),
	}, false, nil, b.child); err != nil {
		return err
	}
	if _, err := s3.NewBucketLifecycleConfiguration(b.ctx, migration+"-lifecycle", &s3.BucketLifecycleConfigurationArgs{
		Bucket: b.migration.ID(), Rules: s3.BucketLifecycleConfigurationRuleArray{lifecycleRule("expire-migration-dumps-after-7d", 7, 0, 0)},
	}, b.child...); err != nil {
		return err
	}

	p := s.backupPrefix
	backupName := b.bucketName("pg-backups")
	if s.backupBucket != "" {
		backupName = pulumi.String(s.backupBucket).ToStringOutput()
	}
	protect := pulumi.Protect(s.protect)
	key, err := kms.NewKey(b.ctx, p+"-kms-key", &kms.KeyArgs{
		Description:       pulumi.String("Encryption key for Dispatch Postgres backup data"),
		EnableKeyRotation: pulumi.Bool(true),
		Policy: b.account.ApplyT(func(account string) string {
			return policyDocument(core.Object{
				{Key: "Sid", Value: "RootAdmin"}, {Key: "Effect", Value: "Allow"},
				{Key: "Principal", Value: core.Object{{Key: "AWS", Value: "arn:aws:iam::" + account + ":root"}}},
				{Key: "Action", Value: "kms:*"}, {Key: "Resource", Value: "*"},
			})
		}).(pulumi.StringOutput),
		Tags: b.tags("-backup"),
	}, withOpts(b.child, protect)...)
	if err != nil {
		return err
	}
	b.backupKey = key
	if _, err := kms.NewAlias(b.ctx, p+"-kms-key-alias", &kms.AliasArgs{
		Name: pulumi.Sprintf("alias/%s", backupName), TargetKeyId: key.KeyId,
	}, withOpts(b.child, protect)...); err != nil {
		return err
	}
	if b.backupBucket, err = newPrivateBucket(b.ctx, p+"-bucket", p, privateBucket{
		physical: backupName, forceDestroy: s.disposable, tags: b.tags("-backup"),
		bucketOpts: []pulumi.ResourceOption{protect},
	}, true, &s3.BucketServerSideEncryptionConfigurationRuleArgs{
		ApplyServerSideEncryptionByDefault: s3.BucketServerSideEncryptionConfigurationRuleApplyServerSideEncryptionByDefaultArgs{
			KmsMasterKeyId: key.Arn, SseAlgorithm: pulumi.String("aws:kms"),
		},
		BucketKeyEnabled: pulumi.Bool(true),
	}, b.child); err != nil {
		return err
	}
	backupVersioning, err := s3.NewBucketVersioningV2(b.ctx, p+"-versioning", &s3.BucketVersioningV2Args{
		Bucket: b.backupBucket.ID(), VersioningConfiguration: s3.BucketVersioningV2VersioningConfigurationArgs{Status: pulumi.String("Enabled")},
	}, b.child...)
	if err != nil {
		return err
	}
	_, err = s3.NewBucketLifecycleConfiguration(b.ctx, p+"-lifecycle", &s3.BucketLifecycleConfigurationArgs{
		Bucket: b.backupBucket.ID(),
		Rules: s3.BucketLifecycleConfigurationRuleArray{
			lifecycleRule("expire-noncurrent-after-90d-and-current-after-365d", 365, 90, 7),
		},
	}, withOpts(b.child, pulumi.DependsOn([]pulumi.Resource{backupVersioning}))...)
	return err
}

const bucketNameSuffixMax = "-000000000000-ap-southeast-4"

func (b *dispatchBuild) bucketName(part string) pulumi.StringOutput {
	return uniqueBucketName(b.s.physical(part), b.s.prefix != "", b.account, b.region)
}

func uniqueBucketName(physical string, prefixed bool, account, region pulumi.StringOutput) pulumi.StringOutput {
	if prefixed {
		return pulumi.String(physical).ToStringOutput()
	}
	return pulumi.Sprintf("%s-%s-%s", physical, account, region)
}
