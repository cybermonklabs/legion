package aws

import (
	"strings"

	awssdk "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/aws/rendering"
)

func newNatsAlarms(ctx *pulumi.Context, comp *NatsService, name string, args *NatsServiceArgs, s natsSettings,
	cluster, region, logGroup pulumi.StringOutput, members []natsMember, tags pulumi.StringMap, adopted []pulumi.ResourceOption,
) (pulumi.StringOutput, error) {
	child := []pulumi.ResourceOption{pulumi.Parent(comp)}
	encrypt, err := alarmTopicEncryption(args.AlarmTopicEncryption, args.AlarmTopicArn != nil)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	topic := alarmTopicSettings{name: name, tags: tags}
	if encrypt {
		caller := awssdk.GetCallerIdentityOutput(ctx, awssdk.GetCallerIdentityOutputArgs{}, pulumi.Parent(comp))
		topic.key = &alarmTopicKey{ids: callerIDs(caller, region, args.Administrators), protect: true}
	}
	arn, err := resolveAlarmTopic(ctx, args.AlarmTopicArn, topic, child)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	for _, filter := range rendering.NatsMetricFilters(s.filterPrefix, s.metricNamespace) {
		if err := newMetricFilter(ctx, filter, logGroup, adopted); err != nil {
			return pulumi.StringOutput{}, err
		}
		alarmName := strings.TrimSuffix(filter.LogicalName, "-filter")
		if _, err := cloudwatch.NewMetricAlarm(ctx, alarmName, &cloudwatch.MetricAlarmArgs{
			Name: pulumi.String(alarmName), AlarmDescription: pulumi.String("NATS reported " + filter.MetricName + ". Read " + s.logGroupName + " for the affected member."),
			Namespace: pulumi.String(filter.MetricNamespace), MetricName: pulumi.String(filter.MetricName),
			Statistic: pulumi.String("Sum"), Period: pulumi.Int(300), EvaluationPeriods: pulumi.Int(1),
			Threshold: pulumi.Float64(1), ComparisonOperator: pulumi.String("GreaterThanOrEqualToThreshold"),
			TreatMissingData: pulumi.String("notBreaching"), AlarmActions: pulumi.Array{arn}, OkActions: pulumi.Array{arn}, Tags: tags,
		}, child...); err != nil {
			return pulumi.StringOutput{}, err
		}
	}
	for _, member := range members {
		alarmName := member.name + "-no-running-task"
		alarm := noRunningTaskAlarm(alarmName, pulumi.String(runningTaskAlarmDescription("NATS member "+member.name, s.logGroupName, false)), cluster, member.service.Name)
		alarm.AlarmActions, alarm.OkActions, alarm.Tags = pulumi.Array{arn}, pulumi.Array{arn}, tags
		if _, err := cloudwatch.NewMetricAlarm(ctx, alarmName, alarm, child...); err != nil {
			return pulumi.StringOutput{}, err
		}
	}
	return arn, nil
}
