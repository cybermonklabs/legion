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

func webhookIntakeBacklogAlarm(ctx *pulumi.Context, name, project string, access core.IntakeQueueAccess, subscription pulumi.StringOutput, channels webhookIntakeAlertChannels, child pulumi.ResourceOption) error {
	filter := pulumi.Sprintf(`metric.type = "pubsub.googleapis.com/subscription/num_undelivered_messages" AND resource.type = "pubsub_subscription" AND resource.labels.project_id = %q AND resource.labels.subscription_id = %q`,
		project, subscription)
	if access.Lane == core.IntakeFailedLane {
		return webhookIntakeAlarm(ctx, name+"-backlog", project, "Webhook intake failed subscription contains deliveries", "WARNING", channels.failed,
			webhookIntakeThreshold(filter, "ALIGN_MAX", "60s", 0, 0), nil, child)
	}
	return webhookIntakeAlarm(ctx, name+"-backlog", project, "Webhook intake "+access.Lane+" backlog", "CRITICAL", channels.page,
		webhookIntakeThreshold(filter, "ALIGN_MIN", "60s", core.IntakeSustainedMinutes, access.PageThreshold), nil, child)
}

func webhookIntakeServiceAlarms(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, receiver *cloudrunv2.Service, channels webhookIntakeAlertChannels, child pulumi.ResourceOption) error {
	receiverLogFilter := pulumi.Sprintf(`resource.type = "cloud_run_revision" AND resource.labels.project_id = %q AND resource.labels.service_name = %q AND resource.labels.location = %q AND log_id("run.googleapis.com/requests") AND httpRequest.requestMethod = "POST" AND httpRequest.requestUrl =~ "/webhook/(github|slack)([?].*)?$" AND httpRequest.status = 503`,
		args.Project, receiver.Name, args.Location)
	refusals, err := logging.NewMetric(ctx, name+"-receiver-refusals", &logging.MetricArgs{
		Project:     pulumi.String(args.Project),
		Filter:      receiverLogFilter,
		Description: pulumi.String("Cloud Run webhook requests answered with HTTP 503"),
	}, child)
	if err != nil {
		return err
	}
	refusalFilter := pulumi.Sprintf(`metric.type = "logging.googleapis.com/user/%s" AND resource.type = "cloud_run_revision" AND resource.labels.project_id = %q`, refusals.Name, args.Project)
	if err := webhookIntakeAlarm(ctx, name+"-receiver-refusals", args.Project, "Webhook intake receiver sustained refusals", "CRITICAL", channels.page,
		webhookIntakeThreshold(refusalFilter, "ALIGN_SUM", "60s", core.IntakeSustainedMinutes, 0), nil, child); err != nil {
		return err
	}

	listener := webhookIntakeListenerFilter(args)
	restartFilter := pulumi.String(`metric.type = "kubernetes.io/container/restart_count" AND ` + listener)
	if err := webhookIntakeAlarm(ctx, name+"-listener-restarts", args.Project, "Webhook intake listener restarted three times within an hour", "CRITICAL", channels.page,
		webhookIntakeThreshold(restartFilter, "ALIGN_DELTA", webhookIntakeSeconds(core.IntakeCrashWindowMinutes), 0, core.IntakeCrashCount-1), nil, child); err != nil {
		return err
	}

	warningFilter := pulumi.String(listener + fmt.Sprintf(` AND jsonPayload.msg = %q`, core.IntakeFailureWarning))
	return webhookIntakeAlarm(ctx, name+"-failure-warning", args.Project, "Webhook intake delivery failing for an hour", "WARNING", channels.warning,
		monitoring.AlertPolicyConditionArgs{ConditionMatchedLog: &monitoring.AlertPolicyConditionConditionMatchedLogArgs{
			Filter: warningFilter,
		}}, &monitoring.AlertPolicyAlertStrategyArgs{
			AutoClose:             pulumi.String("1800s"),
			NotificationRateLimit: &monitoring.AlertPolicyAlertStrategyNotificationRateLimitArgs{Period: pulumi.String("300s")},
		}, child)
}

func webhookIntakeListenerFilter(args *WebhookIntakeArgs) string {
	container := args.ListenerContainer
	if container == "" {
		container = "listener"
	}
	filters := []string{`resource.type = "k8s_container"`}
	for _, label := range []struct{ key, value string }{
		{"project_id", args.Project}, {"container_name", container},
		{"cluster_name", args.ListenerCluster}, {"location", args.ListenerLocation}, {"namespace_name", args.ListenerNamespace},
	} {
		if label.value != "" {
			filters = append(filters, fmt.Sprintf("resource.labels.%s = %q", label.key, label.value))
		}
	}
	return strings.Join(filters, " AND ")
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

func webhookIntakeAlarm(ctx *pulumi.Context, name, project, title, severity string, channels pulumi.StringArrayInput, condition monitoring.AlertPolicyConditionArgs, strategy monitoring.AlertPolicyAlertStrategyPtrInput, child pulumi.ResourceOption) error {
	displayName := pulumi.String(title)
	condition.DisplayName = displayName
	_, err := monitoring.NewAlertPolicy(ctx, name, &monitoring.AlertPolicyArgs{
		Project:              pulumi.String(project),
		DisplayName:          displayName,
		Enabled:              pulumi.Bool(true),
		Severity:             pulumi.String(severity),
		Combiner:             pulumi.String("OR"),
		NotificationChannels: channels,
		Conditions:           monitoring.AlertPolicyConditionArray{condition},
		AlertStrategy:        strategy,
	}, child)
	return err
}

func webhookIntakeSeconds(minutes int) string {
	return fmt.Sprintf("%ds", minutes*60)
}
