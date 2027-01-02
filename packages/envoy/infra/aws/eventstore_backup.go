package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/s3"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/eventstore"
)

const eventStoreBackupPrefix = eventstore.DefaultBackupPrefix

func newEventStoreBackup(ctx *pulumi.Context, name string, role, copyRoleArn pulumi.StringInput, tags pulumi.StringMap, child []pulumi.ResourceOption) (*s3.Bucket, []pulumi.Resource, error) {
	logical := name + "-backups"
	retained := withOpts(child, pulumi.RetainOnDelete(true))
	bucket, err := s3.NewBucket(ctx, logical, &s3.BucketArgs{
		BucketPrefix: pulumi.String("envoy-event-store-"),
		ForceDestroy: pulumi.Bool(false),
		Tags:         tags,
	}, withOpts(retained, pulumi.Protect(true))...)
	if err != nil {
		return nil, nil, err
	}
	publicAccess, err := s3.NewBucketPublicAccessBlock(ctx, logical+"-public-access-block", &s3.BucketPublicAccessBlockArgs{
		Bucket:                bucket.ID(),
		BlockPublicAcls:       pulumi.Bool(true),
		BlockPublicPolicy:     pulumi.Bool(true),
		IgnorePublicAcls:      pulumi.Bool(true),
		RestrictPublicBuckets: pulumi.Bool(true),
	}, retained...)
	if err != nil {
		return nil, nil, err
	}
	ownership, err := s3.NewBucketOwnershipControls(ctx, logical+"-ownership-controls", &s3.BucketOwnershipControlsArgs{
		Bucket: bucket.ID(),
		Rule:   s3.BucketOwnershipControlsRuleArgs{ObjectOwnership: pulumi.String("BucketOwnerEnforced")},
	}, retained...)
	if err != nil {
		return nil, nil, err
	}
	encryption, err := s3.NewBucketServerSideEncryptionConfiguration(ctx, logical+"-encryption", &s3.BucketServerSideEncryptionConfigurationArgs{
		Bucket: bucket.ID(),
		Rules: s3.BucketServerSideEncryptionConfigurationRuleArray{
			s3.BucketServerSideEncryptionConfigurationRuleArgs{
				ApplyServerSideEncryptionByDefault: s3.BucketServerSideEncryptionConfigurationRuleApplyServerSideEncryptionByDefaultArgs{
					SseAlgorithm: pulumi.String("AES256"),
				},
			},
		},
	}, retained...)
	if err != nil {
		return nil, nil, err
	}
	document := bucket.Arn.ApplyT(tlsOnlyPolicy).(pulumi.StringOutput)
	if copyRoleArn != nil {
		document = pulumi.All(bucket.Arn, copyRoleArn).ApplyT(func(v []any) string {
			return bucketPolicy(tlsOnlyStatement(v[0].(string)), copyWriteDenial(v[0].(string), v[1].(string)))
		}).(pulumi.StringOutput)
	}
	policy, err := s3.NewBucketPolicy(ctx, logical+"-policy", &s3.BucketPolicyArgs{
		Bucket: bucket.ID(),
		Policy: document,
	}, retained...)
	if err != nil {
		return nil, nil, err
	}
	versions, err := s3.NewBucketVersioningV2(ctx, logical+"-versioning", &s3.BucketVersioningV2Args{
		Bucket: bucket.ID(), VersioningConfiguration: s3.BucketVersioningV2VersioningConfigurationArgs{Status: pulumi.String("Enabled")},
	}, retained...)
	if err != nil {
		return nil, nil, err
	}
	rule := lifecycleRule("expire-event-store-backups", 30, 30, 7)
	rule.Filter = s3.BucketLifecycleConfigurationRuleFilterArgs{Prefix: pulumi.String(eventStoreBackupPrefix)}
	lifecycle, err := s3.NewBucketLifecycleConfiguration(ctx, logical+"-lifecycle", &s3.BucketLifecycleConfigurationArgs{
		Bucket: bucket.ID(),
		Rules:  s3.BucketLifecycleConfigurationRuleArray{rule},
	}, withOpts(retained, pulumi.DependsOn([]pulumi.Resource{versions}))...)
	if err != nil {
		return nil, nil, err
	}
	grant, err := newInlinePolicy(ctx, name+"-instance-backups", role, bucket.Arn.ApplyT(func(arn string) string {
		objects := arn + "/" + eventStoreBackupPrefix
		return policyDocument(
			allow([]string{"s3:ListBucket"}, arn),
			allow([]string{"s3:GetObject", "s3:PutObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"}, objects+"*"),
			allow([]string{"s3:DeleteObject"}, objects+"*.lock"),
		)
	}).(pulumi.StringOutput), child)
	if err != nil {
		return nil, nil, err
	}
	return bucket, []pulumi.Resource{publicAccess, ownership, encryption, policy, versions, lifecycle, grant}, nil
}

func copyWriteDenial(bucketArn, role string) core.Object {
	return core.Object{
		{Key: "Sid", Value: "DenyTheCopyAnyWrite"},
		{Key: "Effect", Value: "Deny"},
		{Key: "Principal", Value: "*"},
		{Key: "Action", Value: []string{"s3:AbortMultipartUpload", "s3:BypassGovernanceRetention", "s3:Delete*", "s3:Put*", "s3:Replicate*", "s3:RestoreObject"}},
		{Key: "Resource", Value: []string{bucketArn, bucketArn + "/*"}},
		{Key: "Condition", Value: core.Object{{Key: "ArnEquals", Value: core.Object{{Key: "aws:PrincipalArn", Value: role}}}}},
	}
}
