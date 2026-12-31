package gcp_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func webhookIntakeRoutedCondition(t *testing.T, alarm pulumitest.Registration, severity, route string) resource.PropertyMap {
	t.Helper()
	require.True(t, alarm.Inputs["enabled"].BoolValue(), alarm.Name)
	require.Equal(t, severity, alarm.Inputs["severity"].StringValue(), alarm.Name)
	channels := alarm.Inputs["notificationChannels"].ArrayValue()
	input := webhookIntakeTestInputs()[route].AsArray().AsSlice()
	require.Len(t, channels, len(input), alarm.Name)
	for i, channel := range input {
		require.Equal(t, channel.AsString(), channels[i].StringValue(), alarm.Name)
	}
	conditions := alarm.Inputs["conditions"].ArrayValue()
	require.Len(t, conditions, 1, alarm.Name)
	return conditions[0].ObjectValue()
}

func TestWebhookIntakeRefusalAlarmAcceptsAnUnpropagatedMetric(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntake(t, map[string]property.Value{
		"listenerMember": property.New(webhookIntakeTestListenerEmail),
	})
	require.NoError(t, err)

	alarm := m.Named(t, webhookIntakeTestAlertPolicy, "example-receiver-refusals")
	condition := webhookIntakeRoutedCondition(t, alarm, "CRITICAL", "pageNotificationChannels")["conditionPrometheusQueryLanguage"]
	require.True(t, condition.IsObject(), "the threshold API rejects a new log metric until its descriptor propagates")
	promql := condition.ObjectValue()
	require.True(t, promql["disableMetricValidation"].BoolValue())
	require.Contains(t, promql["query"].StringValue(), `__name__="logging.googleapis.com/user/example-observed-refusal-metric"`)

	metric := m.Named(t, "gcp:logging/metric:Metric", "example-receiver-refusals")
	receiver := m.Named(t, webhookIntakeTestService, "example-receiver")
	require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, metric))
	require.Contains(t, metric.RPC.GetPropertyDependencies()["filter"].GetUrns(), webhookIntakeChildURN(t, receiver))
	require.Contains(t, metric.Inputs["filter"].StringValue(),
		fmt.Sprintf(`resource.labels.service_name = %q`, receiver.Inputs["name"].StringValue()))
}

func TestWebhookIntakeBacklogAlarmsUseTheEvaluatorAndSeparateMissingState(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntake(t, nil)
	require.NoError(t, err)

	evaluator := m.Named(t, webhookIntakeTestService, "example-backlog")
	service := evaluator.Inputs["name"].StringValue()
	project := evaluator.Inputs["project"].StringValue()
	location := evaluator.Inputs["location"].StringValue()
	metricType := "gcp:logging/metric:Metric"
	state := m.Named(t, metricType, "example-backlog-state")
	count := m.Named(t, metricType, "example-backlog-count")
	filter := state.Inputs["filter"].StringValue()
	require.Equal(t, filter, count.Inputs["filter"].StringValue(), "state and count come from the same reports")
	require.True(t, count.Inputs["valueExtractor"].IsString(), "the count metric reads a value from each report")
	require.Contains(t, filter, fmt.Sprintf(`resource.labels.project_id = %q`, project))
	require.Contains(t, filter, fmt.Sprintf(`resource.labels.service_name = %q`, service))
	require.Contains(t, filter, fmt.Sprintf(`resource.labels.location = %q`, location))
	for _, metric := range []pulumitest.Registration{state, count} {
		require.Contains(t, evaluator.RPC.GetDependencies(), webhookIntakeChildURN(t, metric))
	}

	stateMetric := `__name__="logging.googleapis.com/user/` + state.Name + `-physical"`
	promql := func(policy, severity, route string) string {
		t.Helper()
		alarm := m.Named(t, webhookIntakeTestAlertPolicy, policy)
		condition := webhookIntakeRoutedCondition(t, alarm, severity, route)["conditionPrometheusQueryLanguage"].ObjectValue()
		require.True(t, condition["disableMetricValidation"].BoolValue())
		require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, state))
		query := condition["query"].StringValue()
		for _, term := range []string{
			stateMetric, `monitored_resource="cloud_run_revision"`,
			fmt.Sprintf(`project_id=%q`, project), fmt.Sprintf(`service_name=%q`, service), fmt.Sprintf(`location=%q`, location),
		} {
			require.Contains(t, query, term)
		}
		return query
	}
	for _, lane := range []string{"ci", "other"} {
		alarm := m.Named(t, webhookIntakeTestAlertPolicy, "example-"+lane+"-backlog")
		routed := webhookIntakeRoutedCondition(t, alarm, "CRITICAL", "pageNotificationChannels")
		require.True(t, routed["conditionMonitoringQueryLanguage"].IsObject(),
			"the lane condition must support holding an open incident when data stops")
		condition := routed["conditionMonitoringQueryLanguage"].ObjectValue()
		require.Equal(t, "EVALUATION_MISSING_DATA_NO_OP", condition["evaluationMissingData"].StringValue())
		require.Equal(t, "60s", condition["duration"].StringValue(), "Monitoring applies missing-data handling at a retest of at least 60 seconds")
		strategy := alarm.Inputs["alertStrategy"].ObjectValue()
		require.Equal(t, "604800s", strategy["autoClose"].StringValue())
		require.Equal(t, resource.NewProperty([]resource.PropertyValue{resource.NewProperty("OPENED"), resource.NewProperty("CLOSED")}), strategy["notificationPrompts"])
		require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, state))
		require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, evaluator))
		relay := m.Named(t, webhookIntakeTestService, "example-backlog-relay")
		require.Contains(t, alarm.RPC.GetDependencies(), webhookIntakeChildURN(t, relay),
			"the lane policy needs the state metric to propagate while the evaluator and relay start")
		query := condition["query"].StringValue()
		for _, term := range []string{
			`fetch cloud_run_revision`, `'logging.googleapis.com/user/` + state.Name + `-physical'`,
			fmt.Sprintf("resource.project_id == '%s'", project),
			fmt.Sprintf("resource.service_name == '%s'", service),
			fmt.Sprintf("resource.location == '%s'", location),
			fmt.Sprintf("metric.lane == '%s'", lane),
			"metric.state == 'open' || (metric.state == 'closed' && metric.measurement == 'current')",
			"filter val() > 0",
			"if(metric.state == 'open', 1, 0)",
			"group_by [metric.lane], [is_open: max(val())]",
			"condition val() > 0",
		} {
			require.Contains(t, query, term)
		}
	}
	blind := promql("example-backlog-blind", "CRITICAL", "pageNotificationChannels")
	require.Contains(t, blind, `lane="ci"`)
	require.Contains(t, blind, `lane="other"`)
	alarm := m.Named(t, webhookIntakeTestAlertPolicy, "example-backlog-blind")
	require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, evaluator))

	warning := promql("example-backlog-unreconciled", "WARNING", "warningNotificationChannels")
	laneWarnings := strings.Split(warning, ") or (")
	require.Len(t, laneWarnings, 2, "one unreconciled lane must suffice for a warning")
	firstLane, secondLane := `lane="ci"`, `lane="other"`
	if strings.Contains(laneWarnings[0], secondLane) {
		firstLane, secondLane = secondLane, firstLane
	}
	require.Contains(t, laneWarnings[0], firstLane)
	require.NotContains(t, laneWarnings[0], secondLane)
	require.Contains(t, laneWarnings[1], secondLane)
	require.NotContains(t, laneWarnings[1], firstLane)

	for _, route := range []struct{ subscription, policy, channel string }{
		{"example-ci", "example-ci-native-backlog", "warningNotificationChannels"},
		{"example-other", "example-other-native-backlog", "warningNotificationChannels"},
		{"example-failed", "example-failed-backlog", "failedNotificationChannels"},
	} {
		subscription := m.Named(t, webhookIntakeTestSubscription, route.subscription)
		alarm := m.Named(t, webhookIntakeTestAlertPolicy, route.policy)
		condition := webhookIntakeRoutedCondition(t, alarm, "WARNING", route.channel)["conditionThreshold"].ObjectValue()
		require.Contains(t, condition["filter"].StringValue(), `metric.type = "pubsub.googleapis.com/subscription/num_undelivered_messages"`)
		require.Contains(t, condition["filter"].StringValue(),
			fmt.Sprintf(`resource.labels.subscription_id = %q`, webhookIntakePhysicalName(subscription.Name, "subscriptions")))
		require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, subscription))
	}
}
