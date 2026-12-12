package aws

import (
	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/kms"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/sns"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// checkAlarmTopicEncryption refuses an alarmTopicEncryption other than key or none, and one beside
// alarmTopicArn, whose topic the operator encrypts.
func checkAlarmTopicEncryption(encryption string, topicArnGiven bool) error {
	if encryption != "" && encryption != "key" && encryption != "none" {
		return core.InputErrorf("alarmTopicEncryption", "alarmTopicEncryption must be key or none")
	}
	if encryption != "" && topicArnGiven {
		return core.InputErrorf("alarmTopicEncryption", "alarmTopicEncryption configures the topic the component makes, and alarmTopicArn names your own: unset one of them")
	}
	return nil
}

// alarmTopicSettings are what a component's alarm topic, made when the consumer names none, is made
// from: the component's name and tags, its alarmTopicEncryption, and for the key the IDs its policy
// names (the account, the region and the administrators) and how the component keeps its keys.
type alarmTopicSettings struct {
	name, encryption    string
	tags                pulumi.StringMap
	ids                 pulumi.AnyOutput // brokerIDs
	protect, disposable bool
}

// newAlarmTopic registers <name>-alarms, an SNS topic with no subscription for a component's
// alarms to page and clear on, and returns its ARN; the consumer subscribes to it to receive them.
// Unless encryption is none, the topic is encrypted under <name>-alarms-key, a key it makes whose
// policy lets the account's CloudWatch alarms publish (alarmTopicKeyPolicy): CloudWatch cannot
// publish to a topic under the AWS-managed alias/aws/sns key, whose policy no one can change.
func newAlarmTopic(ctx *pulumi.Context, t alarmTopicSettings, child []pulumi.ResourceOption) (pulumi.StringOutput, error) {
	args := &sns.TopicArgs{Tags: t.tags}
	if t.encryption != "none" {
		key, err := kms.NewKey(ctx, t.name+"-alarms-key", &kms.KeyArgs{
			Description:          pulumi.String("The alarm topic " + t.name + "-alarms: CloudWatch alarms of this account publish under it"),
			DeletionWindowInDays: pulumi.Int(keyDeletionWindow(t.disposable)),
			EnableKeyRotation:    pulumi.Bool(true),
			Policy: t.ids.ApplyT(func(id any) string {
				return alarmTopicKeyPolicy(id.(brokerIDs), t.name+"-alarms-key-policy")
			}).(pulumi.StringOutput),
			Tags: t.tags,
		}, withOpts(child, pulumi.Protect(t.protect), pulumi.RetainOnDelete(!t.disposable))...)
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
// encrypted topic takes (https://docs.aws.amazon.com/sns/latest/dg/sns-key-management.html); every
// other request that carries a principal ARN is denied every use and change, so only an
// administrator publishes to the topic by hand. CloudWatch's own requests carry a principal ARN
// too, so the deny leaves out the requests whose aws:PrincipalServiceName is CloudWatch's: without
// that, the sandbox refused every alarm's publish ("CloudWatch Alarms does not have authorization
// to access the SNS topic encryption key").
func alarmTopicKeyPolicy(id brokerIDs, policyID string) string {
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
	return keyPolicy(id, policyID, []core.Object{grant}, nil, nil, "",
		core.Field{Key: "StringNotEquals", Value: core.Object{{Key: "aws:PrincipalServiceName", Value: cloudWatch}}})
}

// callerIDs are the brokerIDs of the identity caller answers for, in region: administered by
// admins, or by that identity when admins is empty (callerAdministrators).
func callerIDs(caller awssdk.GetCallerIdentityResultOutput, region pulumi.StringOutput, admins []string) pulumi.AnyOutput {
	return pulumi.All(caller.AccountId(), caller.Arn(), region).ApplyT(func(v []any) brokerIDs {
		id := brokerIDs{account: v[0].(string), region: v[2].(string), admins: admins}
		if len(id.admins) == 0 {
			id.admins = callerAdministrators(id.account, v[1].(string))
		}
		return id
	}).(pulumi.AnyOutput)
}

// keyDeletionWindow is how many days a key the component makes waits before AWS deletes it: the
// shortest, 7, for a disposable stack, otherwise 30.
func keyDeletionWindow(disposable bool) int {
	if disposable {
		return 7
	}
	return 30
}
