package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/kms"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/sns"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

func alarmTopicEncryption(encryption string, topicArnGiven bool) (bool, error) {
	if encryption != "" && encryption != "key" && encryption != "none" {
		return false, core.InputErrorf("alarmTopicEncryption", "alarmTopicEncryption must be key or none")
	}
	if encryption != "" && topicArnGiven {
		return false, core.InputErrorf("alarmTopicEncryption", "alarmTopicEncryption configures the topic the component makes, and alarmTopicArn names your own: unset one of them")
	}
	return !topicArnGiven && encryption != "none", nil
}

type alarmTopicSettings struct {
	name string
	tags pulumi.StringMap
	key  *alarmTopicKey
}

type alarmTopicKey struct {
	ids                 pulumi.AnyOutput
	metadataReaders     []string
	metadataSid         string
	protect, disposable bool
}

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
