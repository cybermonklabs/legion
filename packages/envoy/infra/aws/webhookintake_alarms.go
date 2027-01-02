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

const intakePageMetricGraceSeconds = 180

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

func intakeMetricTotal(first, second cloudwatch.MetricAlarmMetricQueryArgs, graceSeconds int) cloudwatch.MetricAlarmMetricQueryArray {
	// Give the newest minutes time to publish. Gaps in earlier minutes count as zero.
	total := pulumi.Sprintf("IF(EPOCH(%[1]s) <= MAX(EPOCH(%[1]s)) - %[3]d, FILL(%[1]s, 0) + FILL(%[2]s, 0))",
		first.Id, second.Id, graceSeconds)
	return cloudwatch.MetricAlarmMetricQueryArray{first, second, cloudwatch.MetricAlarmMetricQueryArgs{
		Id: pulumi.String("total"), Period: pulumi.Int(60), ReturnData: pulumi.Bool(true), Expression: total,
	}}
}

func newIntakeBacklogAlarm(ctx *pulumi.Context, name string, queueName pulumi.StringInput, access core.IntakeQueueAccess,
	pager, failed pulumi.StringInput, tags pulumi.StringMap, child []pulumi.ResourceOption,
) error {
	dimensions := pulumi.StringMap{"QueueName": queueName}
	statistic, description := "Minimum", "The intake queue has been above its backlog threshold for five consecutive minutes."
	graceSeconds := intakePageMetricGraceSeconds
	limit, minutes, topic := access.PageThreshold, core.IntakeSustainedMinutes, pager
	if access.IsFailed() {
		statistic, description = "Maximum", "The failed webhook queue contains at least one event."
		limit, minutes, topic = 0, 1, failed
		graceSeconds = 120
	}
	alarm := intakeAlarm(description, limit, minutes, "GreaterThanThreshold", topic, tags)
	alarm.MetricQueries = intakeMetricTotal(
		intakeMinuteMetric("visible", "AWS/SQS", "ApproximateNumberOfMessagesVisible", statistic, dimensions),
		intakeMinuteMetric("inflight", "AWS/SQS", "ApproximateNumberOfMessagesNotVisible", statistic, dimensions),
		graceSeconds,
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
		if err := newIntakeBacklogAlarm(ctx, name+"-"+row.Lane+"-backlog", queues[row.Lane].Name, row, pager, args.FailedTopicArn, tags, child); err != nil {
			return err
		}
	}

	refusals := intakeAlarm("The webhook receiver or its load balancer refused requests in five consecutive minutes.",
		0, core.IntakeSustainedMinutes, "GreaterThanThreshold", pager, tags)
	refusals.MetricQueries = intakeMetricTotal(
		intakeMinuteMetric("targets", "AWS/ApplicationELB", "HTTPCode_Target_5XX_Count", "Sum",
			pulumi.StringMap{"LoadBalancer": alb.ArnSuffix, "TargetGroup": targets.ArnSuffix}),
		intakeMinuteMetric("frontend", "AWS/ApplicationELB", "HTTPCode_ELB_5XX_Count", "Sum",
			pulumi.StringMap{"LoadBalancer": alb.ArnSuffix}),
		intakePageMetricGraceSeconds,
	)
	if _, err := cloudwatch.NewMetricAlarm(ctx, name+"-refusals", refusals, child...); err != nil {
		return err
	}

	namespace := "Envoy/WebhookIntake/" + name
	for _, alert := range core.IntakeListenerLogAlerts() {
		alarmName := name + "-" + alert.Name
		if err := newMetricFilter(ctx, rendering.MetricFilter{
			LogicalName: alarmName + "-count", MetricName: alert.Metric, MetricNamespace: namespace,
			Pattern: fmt.Sprintf(`{ $.msg = %q }`, alert.Message),
		}, args.ListenerLogGroupName, child); err != nil {
			return err
		}
		destination := args.WarningTopicArn
		if alert.Page {
			destination = pager
		}
		alarm := intakeAlarm(alert.Summary, 1, 1, "GreaterThanOrEqualToThreshold", destination, tags)
		alarm.Namespace, alarm.MetricName = pulumi.String(namespace), pulumi.String(alert.Metric)
		alarm.Period, alarm.Statistic = pulumi.Int(60), pulumi.String("Sum")
		if _, err := cloudwatch.NewMetricAlarm(ctx, alarmName, alarm, child...); err != nil {
			return err
		}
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
	const crashMetric = "ListenerCrashes"
	const taskDimension = "TaskArn"
	filter, err := cloudwatch.NewLogMetricFilter(ctx, name+"-listener-crash-count", &cloudwatch.LogMetricFilterArgs{
		LogGroupName: logs.Name,
		Pattern:      pulumi.String(`{ $.detail.lastStatus = "STOPPED" && $.detail.stopCode = "EssentialContainerExited" && $.detail.taskArn = * }`),
		MetricTransformation: cloudwatch.LogMetricFilterMetricTransformationArgs{
			Name: pulumi.String(crashMetric), Namespace: pulumi.String(namespace), Value: pulumi.String("1"),
			Unit:       pulumi.String("Count"),
			Dimensions: pulumi.StringMap{taskDimension: pulumi.String("$.detail.taskArn")},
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
	// ECS can deliver the same stop more than once. Take one value per task in each sliding hour.
	period := pulumi.Int(core.IntakeCrashWindowMinutes * 60)
	crash.MetricQueries = cloudwatch.MetricAlarmMetricQueryArray{
		cloudwatch.MetricAlarmMetricQueryArgs{
			Id: pulumi.String("per_task"), Period: period, ReturnData: pulumi.Bool(false),
			Expression: pulumi.String(fmt.Sprintf(`SELECT MAX(%s) FROM SCHEMA(%q, %s) GROUP BY %s`,
				crashMetric, namespace, taskDimension, taskDimension)),
		},
		cloudwatch.MetricAlarmMetricQueryArgs{
			Id: pulumi.String("total"), Period: period, ReturnData: pulumi.Bool(true),
			Expression: pulumi.String("SUM(per_task)"),
		},
	}
	_, err = cloudwatch.NewMetricAlarm(ctx, name+"-listener-crashes", crash, child...)
	return err
}
