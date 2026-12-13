package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/s3"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// privateBucket is what newPrivateBucket makes a bucket from: its physical name, whether a destroy
// empties it first, its tags, the options of the bucket itself (protect, say), apart from the
// children's, and its policy, the TLS-only policy when nil.
type privateBucket struct {
	physical     pulumi.StringOutput
	forceDestroy bool
	tags         pulumi.StringMap
	bucketOpts   []pulumi.ResourceOption
	policy       pulumi.StringInput
}

// newPrivateBucket registers <prefix>-bucket (or bucketLogical when the bucket's own logical name
// differs from the prefix's, as the migration bucket's does) with no public access, bucket-owner
// ownership, AES-256 encryption unless sse is given, and a policy refusing plain HTTP unless b
// carries its own: <prefix>-public-access-block, <prefix>-ownership-controls (when ownership is
// set), <prefix>-encryption and <prefix>-policy. It returns the bucket.
func newPrivateBucket(ctx *pulumi.Context, bucketLogical, prefix string, b privateBucket, ownership bool,
	sse *s3.BucketServerSideEncryptionConfigurationRuleArgs, child []pulumi.ResourceOption,
) (*s3.Bucket, error) {
	bucket, err := s3.NewBucket(ctx, bucketLogical, &s3.BucketArgs{
		Bucket:       b.physical,
		ForceDestroy: pulumi.Bool(b.forceDestroy),
		Tags:         b.tags,
	}, append(append([]pulumi.ResourceOption{}, child...), b.bucketOpts...)...)
	if err != nil {
		return nil, err
	}
	if _, err := s3.NewBucketPublicAccessBlock(ctx, prefix+"-public-access-block", &s3.BucketPublicAccessBlockArgs{
		Bucket:                bucket.ID(),
		BlockPublicAcls:       pulumi.Bool(true),
		BlockPublicPolicy:     pulumi.Bool(true),
		IgnorePublicAcls:      pulumi.Bool(true),
		RestrictPublicBuckets: pulumi.Bool(true),
	}, child...); err != nil {
		return nil, err
	}
	if ownership {
		if _, err := s3.NewBucketOwnershipControls(ctx, prefix+"-ownership-controls", &s3.BucketOwnershipControlsArgs{
			Bucket: bucket.ID(),
			Rule:   s3.BucketOwnershipControlsRuleArgs{ObjectOwnership: pulumi.String("BucketOwnerEnforced")},
		}, child...); err != nil {
			return nil, err
		}
	}
	if sse == nil {
		sse = &s3.BucketServerSideEncryptionConfigurationRuleArgs{
			ApplyServerSideEncryptionByDefault: s3.BucketServerSideEncryptionConfigurationRuleApplyServerSideEncryptionByDefaultArgs{
				SseAlgorithm: pulumi.String("AES256"),
			},
		}
	}
	if _, err := s3.NewBucketServerSideEncryptionConfiguration(ctx, prefix+"-encryption", &s3.BucketServerSideEncryptionConfigurationArgs{
		Bucket: bucket.ID(),
		Rules:  s3.BucketServerSideEncryptionConfigurationRuleArray{*sse},
	}, child...); err != nil {
		return nil, err
	}
	policy := b.policy
	if policy == nil {
		policy = b.physical.ApplyT(func(name string) string { return tlsOnlyPolicy("arn:aws:s3:::" + name) }).(pulumi.StringOutput)
	}
	if _, err := s3.NewBucketPolicy(ctx, prefix+"-policy", &s3.BucketPolicyArgs{
		Bucket: bucket.ID(),
		Policy: policy,
	}, child...); err != nil {
		return nil, err
	}
	return bucket, nil
}

// tlsOnlyPolicy is a bucket policy refusing every request to the bucket at bucketArn, and to its
// objects, made over plain HTTP.
func tlsOnlyPolicy(bucketArn string) string {
	return core.PyJSON(core.Object{
		{Key: "Version", Value: "2012-10-17"},
		{Key: "Statement", Value: []core.Object{{
			{Key: "Sid", Value: "DenyInsecureTransport"},
			{Key: "Effect", Value: "Deny"},
			{Key: "Principal", Value: "*"},
			{Key: "Action", Value: "s3:*"},
			{Key: "Resource", Value: []string{bucketArn, bucketArn + "/*"}},
			{Key: "Condition", Value: core.Object{{Key: "Bool", Value: core.Object{{Key: "aws:SecureTransport", Value: "false"}}}}},
		}}},
	}, core.PyJSONOptions{EnsureASCII: true})
}

// lifecycleRule is one bucket lifecycle rule over every object: id, and the expiry of current
// objects, of noncurrent versions and of incomplete multipart uploads, each in days and unset at 0.
func lifecycleRule(id string, expireDays, noncurrentDays, abortDays int) s3.BucketLifecycleConfigurationRuleArgs {
	rule := s3.BucketLifecycleConfigurationRuleArgs{
		Id:     pulumi.String(id),
		Status: pulumi.String("Enabled"),
		Filter: s3.BucketLifecycleConfigurationRuleFilterArgs{Prefix: pulumi.String("")},
	}
	if expireDays > 0 {
		rule.Expiration = s3.BucketLifecycleConfigurationRuleExpirationArgs{Days: pulumi.Int(expireDays)}
	}
	if noncurrentDays > 0 {
		rule.NoncurrentVersionExpiration = s3.BucketLifecycleConfigurationRuleNoncurrentVersionExpirationArgs{NoncurrentDays: pulumi.Int(noncurrentDays)}
	}
	if abortDays > 0 {
		rule.AbortIncompleteMultipartUpload = s3.BucketLifecycleConfigurationRuleAbortIncompleteMultipartUploadArgs{DaysAfterInitiation: pulumi.Int(abortDays)}
	}
	return rule
}
