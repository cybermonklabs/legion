package aws

import (
	"fmt"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/lb"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/sqs"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
)

func intakeAlarm(description string, limit, periods int, comparison string, topic pulumi.StringInput, tags pulumi.StringMap) *cloudwatch.MetricAlarmArgs {
	return &cloudwatch.MetricAlarmArgs{
		AlarmDescription: pulumi.String(description), Threshold: pulumi.Float64(float64(limit)),
		EvaluationPeriods: pulumi.Int(periods), DatapointsToAlarm: pulumi.Int(periods),
		ComparisonOperator: pulumi.String(comparison), TreatMissingData: pulumi.String("notBreaching"),
		AlarmActions: pulumi.Array{topic}, Tags: tags,
	}
}

func intakeMinuteMetric(id, namespace, metric, stat string, dimensions pulumi.StringMap) cloudwatch.MetricAlarmMetricQueryArgs {
	return cloudwatch.MetricAlarmMetricQueryArgs{
		Id: pulumi.String(id), ReturnData: pulumi.Bool(false),
		Metric: cloudwatch.MetricAlarmMetricQueryMetricArgs{
			Namespace: pulumi.String(namespace), MetricName: pulumi.String(metric), Dimensions: dimensions,
			Period: pulumi.Int(60), Stat: pulumi.String(stat),
		},
	}
}

func intakeMetricTotal(first, second cloudwatch.MetricAlarmMetricQueryArgs, expression string) cloudwatch.MetricAlarmMetricQueryArray {
	return cloudwatch.MetricAlarmMetricQueryArray{first, second, cloudwatch.MetricAlarmMetricQueryArgs{
		Id: pulumi.String("total"), ReturnData: pulumi.Bool(true), Expression: pulumi.String(expression),
	}}
}

func newIntakeBacklogAlarm(ctx *pulumi.Context, name string, queueName pulumi.StringInput, limit, minutes int, topic pulumi.StringInput, tags pulumi.StringMap, child []pulumi.ResourceOption) error {
	dimensions := pulumi.StringMap{"QueueName": queueName}
	statistic, description := "Minimum", "The intake queue has been above its backlog threshold for five consecutive minutes."
	if limit == 0 {
		statistic, description = "Maximum", "The failed webhook queue contains at least one event."
	}
	alarm := intakeAlarm(description, limit, minutes, "GreaterThanThreshold", topic, tags)
	alarm.MetricQueries = intakeMetricTotal(
		intakeMinuteMetric("visible", "AWS/SQS", "ApproximateNumberOfMessagesVisible", statistic, dimensions),
		intakeMinuteMetric("inflight", "AWS/SQS", "ApproximateNumberOfMessagesNotVisible", statistic, dimensions),
		"FILL(visible, 0) + FILL(inflight, 0)",
	)
	_, err := cloudwatch.NewMetricAlarm(ctx, name, alarm, child...)
	return err
}

func newIntakeAlarms(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, topology []core.IntakeQueueAccess,
	queues map[string]*sqs.Queue, alb *lb.LoadBalancer, targets *lb.TargetGroup, tags pulumi.StringMap, child []pulumi.ResourceOption,
) error {
	pager := pulumi.All(args.PagerTopicArn, args.WarningTopicArn, args.FailedTopicArn).ApplyT(func(v []any) (string, error) {
		page := v[0].(string)
		if page == v[1].(string) || page == v[2].(string) {
			return "", core.InputErrorf("pagerTopicArn", "pagerTopicArn must differ from the nonpaging warningTopicArn and failedTopicArn")
		}
		return page, nil
	}).(pulumi.StringOutput)
	for _, row := range topology {
		minutes, topic := core.IntakeSustainedMinutes, pulumi.StringInput(pager)
		if row.PageThreshold == 0 {
			minutes, topic = 1, args.FailedTopicArn
		}
		if err := newIntakeBacklogAlarm(ctx, name+"-"+row.Lane+"-backlog", queues[row.Lane].Name, row.PageThreshold, minutes, topic, tags, child); err != nil {
			return err
		}
	}

	refusals := intakeAlarm("The webhook receiver or its load balancer refused requests in five consecutive minutes.",
		0, core.IntakeSustainedMinutes, "GreaterThanThreshold", pager, tags)
	refusals.MetricQueries = intakeMetricTotal(
		intakeMinuteMetric("targets", "AWS/ApplicationELB", "HTTPCode_Target_5XX_Count", "Sum",
			pulumi.StringMap{"LoadBalancer": alb.ArnSuffix, "TargetGroup": targets.ArnSuffix}),
		intakeMinuteMetric("frontend", "AWS/ApplicationELB", "HTTPCode_ELB_503_Count", "Sum",
			pulumi.StringMap{"LoadBalancer": alb.ArnSuffix}),
		"FILL(targets, 0) + FILL(frontend, 0)",
	)
	if _, err := cloudwatch.NewMetricAlarm(ctx, name+"-refusals", refusals, child...); err != nil {
		return err
	}

	namespace := "Envoy/WebhookIntake/" + name
	if err := newMetricFilter(ctx, rendering.MetricFilter{
		LogicalName: name + "-hour-failure-count", MetricName: "DeliveryFailingForAnHour", MetricNamespace: namespace,
		Pattern: fmt.Sprintf(`{ $.msg = %q }`, core.IntakeFailureWarning),
	}, args.ListenerLogGroupName, child); err != nil {
		return err
	}
	warning := intakeAlarm("A webhook delivery has been failing for an hour.", 1, 1, "GreaterThanOrEqualToThreshold", args.WarningTopicArn, tags)
	warning.Namespace, warning.MetricName = pulumi.String(namespace), pulumi.String("DeliveryFailingForAnHour")
	warning.Period, warning.Statistic = pulumi.Int(60), pulumi.String("Sum")
	if _, err := cloudwatch.NewMetricAlarm(ctx, name+"-hour-failure", warning, child...); err != nil {
		return err
	}
	return newIntakeCrashAlarm(ctx, name, namespace, args.ClusterArn, args.ListenerServiceName, pager, tags, child)
}

func newIntakeCrashAlarm(ctx *pulumi.Context, name, namespace string, cluster, service, pager pulumi.StringInput,
	tags pulumi.StringMap, child []pulumi.ResourceOption,
) error {
	logs, err := newLogGroup(ctx, name+"-listener-stop-logs", "/aws/events/"+name+"-listener-stops", 14, tags, child)
	if err != nil {
		return err
	}
	pattern := pulumi.All(cluster, service).ApplyT(func(v []any) string {
		return core.PyJSON(core.Object{
			{Key: "source", Value: []string{"aws.ecs"}},
			{Key: "detail-type", Value: []string{"ECS Task State Change"}},
			{Key: "detail", Value: core.Object{
				{Key: "clusterArn", Value: []string{v[0].(string)}},
				{Key: "group", Value: []string{"service:" + v[1].(string)}},
				{Key: "lastStatus", Value: []string{"STOPPED"}},
				{Key: "stopCode", Value: []string{"EssentialContainerExited"}},
			}},
		}, core.PyJSONOptions{EnsureASCII: true})
	}).(pulumi.StringOutput)
	rule, err := cloudwatch.NewEventRule(ctx, name+"-listener-stop-events", &cloudwatch.EventRuleArgs{
		EventPattern: pattern, Tags: tags,
	}, child...)
	if err != nil {
		return err
	}
	policy, err := cloudwatch.NewLogResourcePolicy(ctx, name+"-listener-stop-logs-write", &cloudwatch.LogResourcePolicyArgs{
		ResourceArn: logs.Arn,
		PolicyDocument: logs.Arn.ApplyT(func(arn string) string {
			return policyDocument(core.Object{
				{Key: "Effect", Value: "Allow"},
				{Key: "Principal", Value: core.Object{{Key: "Service", Value: []string{"events.amazonaws.com", "delivery.logs.amazonaws.com"}}}},
				{Key: "Action", Value: []string{"logs:CreateLogStream", "logs:PutLogEvents"}},
				{Key: "Resource", Value: arn + ":log-stream:*"},
			})
		}),
	}, child...)
	if err != nil {
		return err
	}
	filter, err := cloudwatch.NewLogMetricFilter(ctx, name+"-listener-crash-count", &cloudwatch.LogMetricFilterArgs{
		LogGroupName: logs.Name,
		Pattern:      pulumi.String(`{ $.detail.lastStatus = "STOPPED" && $.detail.stopCode = "EssentialContainerExited" }`),
		MetricTransformation: cloudwatch.LogMetricFilterMetricTransformationArgs{
			Name: pulumi.String("ListenerCrashes"), Namespace: pulumi.String(namespace), Value: pulumi.String("1"), DefaultValue: pulumi.String("0"),
		},
	}, child...)
	if err != nil {
		return err
	}
	if _, err := cloudwatch.NewEventTarget(ctx, name+"-listener-stop-log-target", &cloudwatch.EventTargetArgs{
		Arn: logs.Arn, Rule: rule.Name,
	}, withOpts(child, pulumi.DependsOn([]pulumi.Resource{policy, filter}))...); err != nil {
		return err
	}
	crash := intakeAlarm("The listener's essential container exited three times within an hour.",
		core.IntakeCrashCount, 1, "GreaterThanOrEqualToThreshold", pager, tags)
	crash.Namespace, crash.MetricName = pulumi.String(namespace), pulumi.String("ListenerCrashes")
	crash.Period, crash.Statistic = pulumi.Int(core.IntakeCrashWindowMinutes*60), pulumi.String("Sum")
	_, err = cloudwatch.NewMetricAlarm(ctx, name+"-listener-crashes", crash, child...)
	return err
}
