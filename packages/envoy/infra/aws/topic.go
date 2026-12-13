package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/kms"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/sns"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// alarmTopicEncryption refuses an alarmTopicEncryption other than key or none, and one beside
// alarmTopicArn, whose topic the operator encrypts. Otherwise it reports whether the component
// makes its alarm topic encrypted under a key it makes: it makes the topic when alarmTopicArn is
// unset, and encrypts it unless the input is none.
func alarmTopicEncryption(encryption string, topicArnGiven bool) (bool, error) {
	if encryption != "" && encryption != "key" && encryption != "none" {
		return false, core.InputErrorf("alarmTopicEncryption", "alarmTopicEncryption must be key or none")
	}
	if encryption != "" && topicArnGiven {
		return false, core.InputErrorf("alarmTopicEncryption", "alarmTopicEncryption configures the topic the component makes, and alarmTopicArn names your own: unset one of them")
	}
	return !topicArnGiven && encryption != "none", nil
}

// alarmTopicSettings are what a component's alarm topic, made when the consumer names none, is made
// from: the component's name and tags, and the key the topic is encrypted under, nil for none.
type alarmTopicSettings struct {
	name string
	tags pulumi.StringMap
	key  *alarmTopicKey
}

// alarmTopicKey is what the key a made alarm topic is encrypted under is made from: the IDs its
// policy names (the account, the region and the administrators), the identities that may read its
// metadata and their statement's Sid, and how the component keeps its keys.
type alarmTopicKey struct {
	ids                 pulumi.AnyOutput // brokerIDs
	metadataReaders     []string
	metadataSid         string
	protect, disposable bool
}

// resolveAlarmTopic returns the ARN of the topic the consumer names, or, when it names none,
// registers <name>-alarms, an SNS topic with no subscription for a component's alarms to page and
// clear on, and returns its ARN; the consumer subscribes to it to receive them. With a key, the
// topic is encrypted under <name>-alarms-key, which it makes and whose policy lets the account's
// CloudWatch alarms publish (alarmTopicKeyPolicy): CloudWatch cannot publish to a topic under the
// AWS-managed alias/aws/sns key, whose policy no one can change.
func resolveAlarmTopic(ctx *pulumi.Context, arn pulumi.StringInput, t alarmTopicSettings,
	child []pulumi.ResourceOption,
) (pulumi.StringOutput, error) {
	if arn != nil {
		return arn.ToStringOutput(), nil
	}
	args := &sns.TopicArgs{Tags: t.tags}
	if k := t.key; k != nil {
		key, err := kms.NewKey(ctx, t.name+"-alarms-key", &kms.KeyArgs{
			Description:          pulumi.String("The alarm topic " + t.name + "-alarms: CloudWatch alarms of this account publish under it"),
			DeletionWindowInDays: pulumi.Int(keyDeletionWindow(k.disposable)),
			EnableKeyRotation:    pulumi.Bool(true),
			Policy: k.ids.ApplyT(func(id any) string {
				return alarmTopicKeyPolicy(id.(brokerIDs), t.name+"-alarms-key-policy", k.metadataReaders, k.metadataSid)
			}).(pulumi.StringOutput),
			Tags: t.tags,
		}, withOpts(child, pulumi.Protect(k.protect), pulumi.RetainOnDelete(!k.disposable))...)
		if err != nil {
			return pulumi.StringOutput{}, err
		}
		args.KmsMasterKeyId = key.Arn
	}
	topic, err := sns.NewTopic(ctx, t.name+"-alarms", args, child...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	return topic.Arn, nil
}

// alarmTopicKeyPolicy is the alarm topic key's policy: the administrators hold kms:*; CloudWatch,
// for an alarm of the account, generates data keys and decrypts, the two actions publishing to an
// encrypted topic takes (https://docs.aws.amazon.com/sns/latest/dg/sns-key-management.html); the
// metadata readers read the key's metadata under metadataSid; every other request that carries a
// principal ARN is denied every use and change, so only an administrator publishes to the topic by
// hand. CloudWatch's own requests carry a principal ARN too, so the deny leaves out the requests
// whose aws:PrincipalServiceName is CloudWatch's: without that, the sandbox refused every alarm's
// publish ("CloudWatch Alarms does not have authorization to access the SNS topic encryption key").
func alarmTopicKeyPolicy(id brokerIDs, policyID string, metadataReaders []string, metadataSid string) string {
	const cloudWatch = "cloudwatch.amazonaws.com"
	grant := core.Object{
		{Key: "Sid", Value: "CloudWatchAlarmsPublish"}, {Key: "Effect", Value: "Allow"},
		{Key: "Principal", Value: core.Object{{Key: "Service", Value: cloudWatch}}},
		{Key: "Action", Value: []string{"kms:GenerateDataKey*", "kms:Decrypt"}}, {Key: "Resource", Value: "*"},
		{Key: "Condition", Value: core.Object{
			{Key: "StringEquals", Value: core.Object{{Key: "aws:SourceAccount", Value: id.account}}},
			{Key: "ArnLike", Value: core.Object{{Key: "aws:SourceArn", Value: "arn:aws:cloudwatch:" + id.region + ":" + id.account + ":alarm:*"}}},
		}},
	}
	return keyPolicy(id, policyID, []core.Object{grant}, nil, metadataReaders, metadataSid,
		core.Field{Key: "StringNotEquals", Value: core.Object{{Key: "aws:PrincipalServiceName", Value: cloudWatch}}})
}
