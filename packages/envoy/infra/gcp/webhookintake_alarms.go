package gcp

import (
	"fmt"
	"strings"
	"time"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/cloudrunv2"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/logging"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/monitoring"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/intake/backlog"
)

func webhookIntakeNativeBacklogAlarm(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, access core.IntakeQueueAccess, subscription pulumi.StringOutput, channels webhookIntakeAlertChannels, child pulumi.ResourceOption) error {
	filter := pulumi.Sprintf(`metric.type = "pubsub.googleapis.com/subscription/num_undelivered_messages" AND resource.type = "pubsub_subscription" AND resource.labels.project_id = %q AND resource.labels.subscription_id = %q`,
		args.Project, subscription)
	if access.IsFailed() {
		return webhookIntakeAlarm(ctx, name+"-backlog", args, "Webhook intake failed subscription contains deliveries", "WARNING", channels.failed,
			webhookIntakeThreshold(filter, "ALIGN_MAX", "60s", 0, 0), nil, child)
	}
	return webhookIntakeAlarm(ctx, name+"-native-backlog", args, "Webhook intake "+access.Lane+" native backlog", "WARNING", channels.warning,
		webhookIntakeThreshold(filter, "ALIGN_MIN", "60s", core.IntakeSustainedMinutes, access.PageThreshold), nil, child)
}

func webhookIntakeBacklogMetrics(ctx *pulumi.Context, name, serviceName string, args *WebhookIntakeArgs, child pulumi.ResourceOption) (*logging.Metric, *logging.Metric, error) {
	project := pulumi.String(args.Project)
	work := core.IntakeWorkQueues()
	lanes := make([]string, len(work))
	for i, queue := range work {
		lanes[i] = fmt.Sprintf("%q", queue.Lane)
	}
	filter := pulumi.String(webhookIntakeCloudRunStdoutFilter(args, serviceName) +
		fmt.Sprintf(` AND jsonPayload.msg = %q AND jsonPayload.lane = (%s) AND jsonPayload.state = ("open" OR "closed") AND jsonPayload.measurement = ("current" OR "unreconciled") AND jsonPayload.count >= 0`, backlog.StateMessage, strings.Join(lanes, " OR ")))
	lane := logging.MetricMetricDescriptorLabelArgs{Key: pulumi.String("lane"), ValueType: pulumi.String("STRING")}
	state, err := logging.NewMetric(ctx, name+"-state", &logging.MetricArgs{
		Project:     project,
		Filter:      filter,
		Description: pulumi.String("Checkpointed webhook intake backlog state reports"),
		MetricDescriptor: &logging.MetricMetricDescriptorArgs{
			MetricKind: pulumi.String("DELTA"),
			ValueType:  pulumi.String("INT64"),
			Labels: logging.MetricMetricDescriptorLabelArray{
				lane,
				logging.MetricMetricDescriptorLabelArgs{Key: pulumi.String("state"), ValueType: pulumi.String("STRING")},
				logging.MetricMetricDescriptorLabelArgs{Key: pulumi.String("measurement"), ValueType: pulumi.String("STRING")},
				logging.MetricMetricDescriptorLabelArgs{Key: pulumi.String("transport"), ValueType: pulumi.String("STRING")},
			},
		},
		LabelExtractors: pulumi.StringMap{
			"lane":        pulumi.String("EXTRACT(jsonPayload.lane)"),
			"state":       pulumi.String("EXTRACT(jsonPayload.state)"),
			"measurement": pulumi.String("EXTRACT(jsonPayload.measurement)"),
			"transport":   pulumi.String("EXTRACT(jsonPayload.transport)"),
		},
	}, child)
	if err != nil {
		return nil, nil, err
	}
	count, err := logging.NewMetric(ctx, name+"-count", &logging.MetricArgs{
		Project:        project,
		Filter:         filter,
		Description:    pulumi.String("Checkpointed webhook intake backlog counts"),
		ValueExtractor: pulumi.String("EXTRACT(jsonPayload.count)"),
		MetricDescriptor: &logging.MetricMetricDescriptorArgs{
			MetricKind: pulumi.String("DELTA"), ValueType: pulumi.String("DISTRIBUTION"),
			Labels: logging.MetricMetricDescriptorLabelArray{lane},
		},
		LabelExtractors: pulumi.StringMap{"lane": pulumi.String("EXTRACT(jsonPayload.lane)")},
		BucketOptions: &logging.MetricBucketOptionsArgs{
			ExponentialBuckets: &logging.MetricBucketOptionsExponentialBucketsArgs{
				GrowthFactor: pulumi.Float64(2), Scale: pulumi.Float64(1), NumFiniteBuckets: pulumi.Int(16),
			},
		},
	}, child)
	return state, count, err
}

func webhookIntakeEvaluatorAlarms(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, service, relay *cloudrunv2.Service, state, progress *logging.Metric, rawSubscription, batchSubscription pulumi.StringOutput, channels webhookIntakeAlertChannels, child pulumi.ResourceOption) error {
	selector := `__name__="logging.googleapis.com/user/%s", monitored_resource="cloud_run_revision", project_id=%q, service_name=%q, location=%q`
	series := pulumi.Sprintf(selector, state.Name, args.Project, service.Name, args.Location)
	latestPositive := func(selector string) string {
		return fmt.Sprintf(`max_over_time((max(timestamp(%[1]s) and (%[1]s > 0)))[1h:30s])`, selector)
	}
	latest := func(base, labels string) string {
		return latestPositive("{" + base + ", " + labels + "}")
	}
	work := core.IntakeWorkQueues()
	lanePolicy := pulumi.Composite(child, pulumi.DependsOn([]pulumi.Resource{relay}))
	for _, queue := range work {
		lane := queue.Lane
		query := pulumi.Sprintf(`fetch cloud_run_revision
| metric 'logging.googleapis.com/user/%s'
| filter resource.project_id == '%s' && resource.service_name == '%s' && resource.location == '%s' && metric.lane == '%s'
| filter metric.state == 'open' || (metric.state == 'closed' && metric.measurement == 'current')
| group_by 1m, [reports: sum(val())]
| every 1m
| filter val() > 0
| value [is_open: if(metric.state == 'open', 1, 0)]
| group_by [metric.lane], [is_open: max(val())]
| condition val() > 0`, state.Name, args.Project, service.Name, args.Location, lane)
		condition := monitoring.AlertPolicyConditionArgs{
			ConditionMonitoringQueryLanguage: &monitoring.AlertPolicyConditionConditionMonitoringQueryLanguageArgs{
				Query:                 query,
				Duration:              pulumi.String("60s"),
				EvaluationMissingData: pulumi.String("EVALUATION_MISSING_DATA_NO_OP"),
			},
		}
		strategy := &monitoring.AlertPolicyAlertStrategyArgs{
			AutoClose:           pulumi.String("604800s"),
			NotificationPrompts: pulumi.StringArray{pulumi.String("OPENED"), pulumi.String("CLOSED")},
		}
		if err := webhookIntakeAlarm(ctx, name+"-"+lane+"-backlog", args,
			"Webhook intake "+lane+" backlog", "CRITICAL", channels.page, condition, strategy, lanePolicy); err != nil {
			return err
		}
	}
	relaySeries := pulumi.Sprintf(selector, progress.Name, args.Project, relay.Name, args.Location)
	countAge := func(subscription pulumi.StringOutput) pulumi.StringOutput {
		return pulumi.Sprintf(`max({__name__="pubsub.googleapis.com/subscription/oldest_unacked_message_age_by_region", monitored_resource="pubsub_subscription", project_id=%q, subscription_id=%q}) > 120`,
			args.Project, subscription)
	}
	blind := pulumi.All(series, relaySeries, countAge(rawSubscription), countAge(batchSubscription), service.CreateTime, relay.CreateTime).ApplyT(func(values []any) (string, error) {
		evaluatorCreated, err := time.Parse(time.RFC3339Nano, values[4].(string))
		if err != nil {
			return "", fmt.Errorf("read webhook intake backlog evaluator creation time: %w", err)
		}
		relayCreated, err := time.Parse(time.RFC3339Nano, values[5].(string))
		if err != nil {
			return "", fmt.Errorf("read webhook intake count relay creation time: %w", err)
		}
		checks := []string{
			fmt.Sprintf(`absent(max(max_over_time({%s}[2m])) > 0)`, values[1].(string)),
			"(" + values[2].(string) + ")",
			"(" + values[3].(string) + ")",
			fmt.Sprintf(`max(max_over_time({%s, transport="untrusted"}[6m])) > 0`, values[0].(string)),
		}
		for _, queue := range work {
			checks = append(checks, fmt.Sprintf(`absent(max(max_over_time({%s, lane=%q}[2m])) > 0)`, values[0].(string), queue.Lane))
		}
		readyAfter := evaluatorCreated.Add(6 * time.Minute)
		if relayCreated.After(evaluatorCreated) {
			readyAfter = relayCreated.Add(6 * time.Minute)
		}
		if readyAfter.Nanosecond() != 0 {
			readyAfter = readyAfter.Truncate(time.Second).Add(time.Second)
		}
		return fmt.Sprintf("(%s) and on() (vector(time()) >= %d)", strings.Join(checks, " or "), readyAfter.Unix()), nil
	}).(pulumi.StringOutput)
	if err := webhookIntakeAlarm(ctx, name+"-backlog-blind", args, "Webhook intake backlog measurement unavailable", "CRITICAL", channels.page,
		webhookIntakePrometheusCondition(blind, "0s"), nil, child); err != nil {
		return err
	}
	unreconciled := series.ApplyT(func(labels string) string {
		checks := make([]string, 0, len(work))
		for _, queue := range work {
			base := fmt.Sprintf(`%s, lane=%q`, labels, queue.Lane)
			stale := latest(base, `measurement="unreconciled"`)
			current := latest(base, `measurement="current"`)
			checks = append(checks, fmt.Sprintf(`(%s >= (%s or vector(0)))`, stale, current))
		}
		return strings.Join(checks, " or ")
	}).(pulumi.StringOutput)
	return webhookIntakeAlarm(ctx, name+"-backlog-unreconciled", args, "Webhook intake backlog measurement is unreconciled", "WARNING", channels.warning,
		webhookIntakePrometheusCondition(unreconciled, "0s"), nil, child)
}

func webhookIntakeServiceAlarms(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, receiver *cloudrunv2.Service, channels webhookIntakeAlertChannels, child pulumi.ResourceOption) error {
	var receiverLogFilter, receiverLabels pulumi.StringOutput
	var description string
	if receiver != nil {
		receiverLogFilter = pulumi.Sprintf(`resource.type = "cloud_run_revision" AND resource.labels.project_id = %q AND resource.labels.service_name = %q AND resource.labels.location = %q AND log_id("run.googleapis.com/requests") AND httpRequest.requestMethod = "POST" AND httpRequest.requestUrl =~ "^https?://[^/]+/webhook/(%s|%s)([?].*)?$" AND ((httpRequest.status >= 500 AND httpRequest.status < 600) OR httpRequest.status = 429)`,
			args.Project, receiver.Name, args.Location, core.IntakeGitHubRoute, core.IntakeSlackRoute)
		receiverLabels = pulumi.Sprintf(`monitored_resource="cloud_run_revision", project_id=%q, service_name=%q, location=%q`,
			args.Project, receiver.Name, args.Location)
		description = "Cloud Run webhook POSTs answered with HTTP 5xx or 429"
	} else {
		container := args.KubernetesReceiver.Container
		receiverLogFilter = pulumi.Sprintf(`%s AND log_id("stderr") AND jsonPayload.msg = "intake refused" AND jsonPayload.route = (%q OR %q) AND jsonPayload.reason = ("no_room" OR "store_timeout" OR "store_error")`,
			webhookIntakePodFilter(args, container), core.IntakeGitHubRoute, core.IntakeSlackRoute)
		receiverLabels = pulumi.Sprintf(`monitored_resource="k8s_container", project_id=%q, container_name=%q, cluster_name=%q, location=%q, namespace_name=%q`,
			args.Project, container, args.ListenerCluster, args.ListenerLocation, args.ListenerNamespace)
		description = "Temporary webhook refusals reported by the Kubernetes receiver application"
	}
	refusals, err := logging.NewMetric(ctx, name+"-receiver-refusals", &logging.MetricArgs{
		Project:     pulumi.String(args.Project),
		Filter:      receiverLogFilter,
		Description: pulumi.String(description),
	}, child)
	if err != nil {
		return err
	}
	selector := pulumi.Sprintf(`{__name__="logging.googleapis.com/user/%s", %s}`, refusals.Name, receiverLabels)
	query := selector.ApplyT(func(series string) string {
		minuteChecks := make([]string, core.IntakeSustainedMinutes)
		for minute := range minuteChecks {
			minuteChecks[minute] = fmt.Sprintf(`(sum(sum_over_time(%s[59s] offset %dm)) > 0)`, series, minute+2)
		}
		return strings.Join(minuteChecks, " and ")
	}).(pulumi.StringOutput)
	refusalCondition := webhookIntakePrometheusCondition(query, "0s")
	if err := webhookIntakeAlarm(ctx, name+"-receiver-refusals", args, "Webhook intake receiver sustained refusals", "CRITICAL", channels.page,
		refusalCondition, nil, child); err != nil {
		return err
	}

	listener := webhookIntakeListenerFilter(args)
	restartFilter := pulumi.String(`metric.type = "kubernetes.io/container/restart_count" AND ` + listener)
	if err := webhookIntakeAlarm(ctx, name+"-listener-restarts", args, "Webhook intake listener restarted three times within an hour", "CRITICAL", channels.page,
		webhookIntakeThreshold(restartFilter, "ALIGN_DELTA", webhookIntakeSeconds(core.IntakeCrashWindowMinutes), 0, core.IntakeCrashCount-1), nil, child); err != nil {
		return err
	}

	warningFilter := pulumi.String(listener + fmt.Sprintf(` AND jsonPayload.msg = %q`, core.IntakeFailureWarning))
	return webhookIntakeAlarm(ctx, name+"-failure-warning", args, "Webhook intake delivery failing for an hour", "WARNING", channels.warning,
		monitoring.AlertPolicyConditionArgs{ConditionMatchedLog: &monitoring.AlertPolicyConditionConditionMatchedLogArgs{
			Filter: warningFilter,
		}}, &monitoring.AlertPolicyAlertStrategyArgs{
			AutoClose:             pulumi.String("1800s"),
			NotificationRateLimit: &monitoring.AlertPolicyAlertStrategyNotificationRateLimitArgs{Period: pulumi.String("300s")},
		}, child)
}

func webhookIntakePrometheusCondition(query pulumi.StringInput, duration string) monitoring.AlertPolicyConditionArgs {
	return monitoring.AlertPolicyConditionArgs{
		ConditionPrometheusQueryLanguage: &monitoring.AlertPolicyConditionConditionPrometheusQueryLanguageArgs{
			Query:                   query.ToStringOutput(),
			Duration:                pulumi.String(duration),
			EvaluationInterval:      pulumi.String("30s"),
			DisableMetricValidation: pulumi.Bool(true),
		},
	}
}

func webhookIntakeListenerFilter(args *WebhookIntakeArgs) string {
	return webhookIntakePodFilter(args, args.ListenerContainer)
}

func webhookIntakePodFilter(args *WebhookIntakeArgs, container string) string {
	return fmt.Sprintf(`resource.type = "k8s_container" AND resource.labels.project_id = %q AND resource.labels.container_name = %q AND resource.labels.cluster_name = %q AND resource.labels.location = %q AND resource.labels.namespace_name = %q`,
		args.Project, container, args.ListenerCluster, args.ListenerLocation, args.ListenerNamespace)
}

func webhookIntakeThreshold(filter pulumi.StringInput, aligner, alignmentPeriod string, sustainedMinutes, threshold int) monitoring.AlertPolicyConditionArgs {
	thresholdCondition := &monitoring.AlertPolicyConditionConditionThresholdArgs{
		Filter:         filter.ToStringOutput(),
		Comparison:     pulumi.String("COMPARISON_GT"),
		ThresholdValue: pulumi.Float64(threshold),
		Duration:       pulumi.String(webhookIntakeSeconds(sustainedMinutes)),
		Aggregations: monitoring.AlertPolicyConditionConditionThresholdAggregationArray{
			monitoring.AlertPolicyConditionConditionThresholdAggregationArgs{
				AlignmentPeriod:    pulumi.String(alignmentPeriod),
				PerSeriesAligner:   pulumi.String(aligner),
				CrossSeriesReducer: pulumi.String("REDUCE_SUM"),
			},
		},
	}
	if sustainedMinutes > 0 {
		thresholdCondition.EvaluationMissingData = pulumi.String("EVALUATION_MISSING_DATA_INACTIVE")
	}
	return monitoring.AlertPolicyConditionArgs{ConditionThreshold: thresholdCondition}
}

func webhookIntakeAlarm(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, title, severity string, channels pulumi.StringArrayInput, condition monitoring.AlertPolicyConditionArgs, strategy monitoring.AlertPolicyAlertStrategyPtrInput, child pulumi.ResourceOption) error {
	displayName := pulumi.String(title)
	condition.DisplayName = displayName
	var labels pulumi.StringMapInput
	if severity == "CRITICAL" {
		labels = args.PageUserLabels
	}
	_, err := monitoring.NewAlertPolicy(ctx, name, &monitoring.AlertPolicyArgs{
		Project:              pulumi.String(args.Project),
		DisplayName:          displayName,
		Enabled:              pulumi.Bool(true),
		Severity:             pulumi.String(severity),
		Combiner:             pulumi.String("OR"),
		NotificationChannels: channels,
		Conditions:           monitoring.AlertPolicyConditionArray{condition},
		AlertStrategy:        strategy,
		UserLabels:           labels,
	}, child)
	return err
}

func webhookIntakeSeconds(minutes int) string {
	return fmt.Sprintf("%ds", minutes*60)
}
