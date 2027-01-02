package gcp

import (
	"fmt"
	"strings"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/cloudrunv2"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/logging"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/monitoring"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

func webhookIntakeBacklogAlarms(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, lanes map[string]webhookIntakeLane, channels webhookIntakeAlertChannels, child pulumi.ResourceOption) error {
	var absent monitoring.AlertPolicyConditionArray
	for _, work := range core.IntakeWorkQueues() {
		subscription := lanes[work.Lane].subscription
		filter := webhookIntakeSubscriptionFilter("pubsub.googleapis.com/subscription/num_unacked_messages_by_region", args.Project, subscription.Name)
		threshold := webhookIntakeThreshold(filter, "ALIGN_MIN", "60s", 2, work.PageThreshold)
		if err := webhookIntakeAlarm(ctx, name+"-"+work.Lane+"-backlog", args, "Webhook intake "+work.Lane+" backlog", "CRITICAL", channels.page, threshold, nil, child); err != nil {
			return err
		}
		absent = append(absent, monitoring.AlertPolicyConditionArgs{
			DisplayName: pulumi.String("Webhook intake " + work.Lane + " backlog measurement unavailable"),
			ConditionAbsent: &monitoring.AlertPolicyConditionConditionAbsentArgs{
				Filter:   filter,
				Duration: pulumi.String("300s"),
				Aggregations: monitoring.AlertPolicyConditionConditionAbsentAggregationArray{
					monitoring.AlertPolicyConditionConditionAbsentAggregationArgs{
						AlignmentPeriod:    pulumi.String("60s"),
						PerSeriesAligner:   pulumi.String("ALIGN_MIN"),
						CrossSeriesReducer: pulumi.String("REDUCE_SUM"),
					},
				},
			},
		})
	}
	if err := webhookIntakeAlarmConditions(ctx, name+"-backlog-blind", args, "Webhook intake backlog measurement unavailable", "CRITICAL", channels.page, absent, nil, child); err != nil {
		return err
	}

	failed := lanes[core.IntakeFailedLane].subscription
	filter := webhookIntakeSubscriptionFilter("pubsub.googleapis.com/subscription/num_undelivered_messages", args.Project, failed.Name)
	return webhookIntakeAlarm(ctx, name+"-failed-backlog", args, "Webhook intake failed subscription contains deliveries", "WARNING", channels.failed,
		webhookIntakeThreshold(filter, "ALIGN_MAX", "60s", 0, 0), nil, child)
}

func webhookIntakeSubscriptionFilter(metric, project string, subscription pulumi.StringOutput) pulumi.StringOutput {
	return pulumi.Sprintf(`metric.type = %q AND resource.type = "pubsub_subscription" AND resource.labels.project_id = %q AND resource.labels.subscription_id = %q`,
		metric, project, subscription)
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

	for _, alert := range core.IntakeListenerLogAlerts() {
		suffix, title, severity, destinations := alert.Name, alert.Summary, "CRITICAL", channels.page
		if !alert.Page {
			suffix, title, severity, destinations = "failure-warning", "Webhook intake delivery failing for an hour", "WARNING", channels.warning
		}
		match := monitoring.AlertPolicyConditionArgs{ConditionMatchedLog: &monitoring.AlertPolicyConditionConditionMatchedLogArgs{
			Filter: pulumi.String(listener + fmt.Sprintf(` AND jsonPayload.msg = %q`, alert.Message)),
		}}
		strategy := &monitoring.AlertPolicyAlertStrategyArgs{
			AutoClose:             pulumi.String("1800s"),
			NotificationRateLimit: &monitoring.AlertPolicyAlertStrategyNotificationRateLimitArgs{Period: pulumi.String("300s")},
		}
		if err := webhookIntakeAlarm(ctx, name+"-"+suffix, args, title, severity, destinations, match, strategy, child); err != nil {
			return err
		}
	}
	return nil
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
		thresholdCondition.EvaluationMissingData = pulumi.String("EVALUATION_MISSING_DATA_NO_OP")
	}
	return monitoring.AlertPolicyConditionArgs{ConditionThreshold: thresholdCondition}
}

func webhookIntakeAlarm(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, title, severity string, channels pulumi.StringArrayInput, condition monitoring.AlertPolicyConditionArgs, strategy monitoring.AlertPolicyAlertStrategyPtrInput, child pulumi.ResourceOption) error {
	condition.DisplayName = pulumi.String(title)
	return webhookIntakeAlarmConditions(ctx, name, args, title, severity, channels, monitoring.AlertPolicyConditionArray{condition}, strategy, child)
}

func webhookIntakeAlarmConditions(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, title, severity string, channels pulumi.StringArrayInput, conditions monitoring.AlertPolicyConditionArray, strategy monitoring.AlertPolicyAlertStrategyPtrInput, child pulumi.ResourceOption) error {
	var labels pulumi.StringMapInput
	if severity == "CRITICAL" {
		labels = args.PageUserLabels
	}
	_, err := monitoring.NewAlertPolicy(ctx, name, &monitoring.AlertPolicyArgs{
		Project:              pulumi.String(args.Project),
		DisplayName:          pulumi.String(title),
		Enabled:              pulumi.Bool(true),
		Severity:             pulumi.String(severity),
		Combiner:             pulumi.String("OR"),
		NotificationChannels: channels,
		Conditions:           conditions,
		AlertStrategy:        strategy,
		UserLabels:           labels,
	}, child)
	return err
}

func webhookIntakeSeconds(minutes int) string {
	return fmt.Sprintf("%ds", minutes*60)
}
