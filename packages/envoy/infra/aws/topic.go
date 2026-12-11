package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/sns"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// newAlarmTopic registers <name>-alarms, an SNS topic with no subscription for a component's
// alarms to page and clear on when the consumer names none, and returns its ARN. The consumer
// subscribes to it to receive them.
func newAlarmTopic(ctx *pulumi.Context, name string, tags pulumi.StringMap, child []pulumi.ResourceOption) (pulumi.StringOutput, error) {
	topic, err := sns.NewTopic(ctx, name+"-alarms", &sns.TopicArgs{Tags: tags}, child...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	return topic.Arn, nil
}
