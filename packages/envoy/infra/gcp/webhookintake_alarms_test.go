package gcp_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

func TestWebhookIntakeRefusalAlarmAcceptsAnUnpropagatedMetric(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntake(t, map[string]property.Value{
		"listenerMember": property.New(webhookIntakeTestListenerEmail),
	})
	require.NoError(t, err)

	alarm := m.Named(t, webhookIntakeTestAlertPolicy, "example-receiver-refusals")
	conditions := alarm.Inputs["conditions"].ArrayValue()
	require.Len(t, conditions, 1)
	condition := conditions[0].ObjectValue()["conditionPrometheusQueryLanguage"]
	require.True(t, condition.IsObject(), "the threshold API rejects a new log metric until its descriptor propagates")
	promql := condition.ObjectValue()
	require.Equal(t, true, promql["disableMetricValidation"].BoolValue())
	require.Contains(t, promql["query"].StringValue(), `__name__="logging.googleapis.com/user/example-observed-refusal-metric"`)

	metric := m.Named(t, "gcp:logging/metric:Metric", "example-receiver-refusals")
	filter := metric.Inputs["filter"].StringValue()
	require.Contains(t, filter, `httpRequest.requestMethod = "POST"`)
	require.Contains(t, filter, `httpRequest.status >= 500 AND httpRequest.status < 600`)
	require.Contains(t, filter, `httpRequest.status = 429`)
	require.Equal(t, "CRITICAL", alarm.Inputs["severity"].StringValue())
	channels := alarm.Inputs["notificationChannels"].ArrayValue()
	require.Len(t, channels, 1)
	require.Equal(t, "projects/example-intake/notificationChannels/1", channels[0].StringValue())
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
	for _, metric := range []string{
		state.Inputs["filter"].StringValue(),
		count.Inputs["filter"].StringValue(),
	} {
		require.Contains(t, metric, `log_id("run.googleapis.com/stdout")`)
		require.Contains(t, metric, `resource.type = "cloud_run_revision"`)
		require.Contains(t, metric, fmt.Sprintf(`resource.labels.project_id = %q`, project))
		require.Contains(t, metric, fmt.Sprintf(`resource.labels.service_name = %q`, service))
		require.Contains(t, metric, fmt.Sprintf(`resource.labels.location = %q`, location))
		require.Contains(t, metric, `jsonPayload.msg = "intake backlog state"`)
		require.Contains(t, metric, `jsonPayload.count >= 0`)
	}
	require.Equal(t, "EXTRACT(jsonPayload.count)", count.Inputs["valueExtractor"].StringValue())
	require.Equal(t, "DISTRIBUTION", count.Inputs["metricDescriptor"].ObjectValue()["valueType"].StringValue())
	require.Equal(t, map[string]any{
		"lane": "EXTRACT(jsonPayload.lane)", "state": "EXTRACT(jsonPayload.state)", "measurement": "EXTRACT(jsonPayload.measurement)",
	}, state.Inputs["labelExtractors"].ObjectValue().Mappable())

	stateMetric := `__name__="logging.googleapis.com/user/` + state.Name + `-physical"`
	promql := func(policy, severity, channel, duration string) string {
		t.Helper()
		alarm := m.Named(t, webhookIntakeTestAlertPolicy, policy)
		require.Equal(t, severity, alarm.Inputs["severity"].StringValue())
		channels := alarm.Inputs["notificationChannels"].ArrayValue()
		require.Len(t, channels, 1)
		require.Equal(t, "projects/"+project+"/notificationChannels/"+channel, channels[0].StringValue())
		conditions := alarm.Inputs["conditions"].ArrayValue()
		require.Len(t, conditions, 1)
		condition := conditions[0].ObjectValue()["conditionPrometheusQueryLanguage"].ObjectValue()
		require.True(t, condition["disableMetricValidation"].BoolValue())
		require.Equal(t, duration, condition["duration"].StringValue())
		require.Equal(t, "30s", condition["evaluationInterval"].StringValue())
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
		backlog := promql("example-"+lane+"-backlog", "CRITICAL", "1", "0s")
		require.Contains(t, backlog, fmt.Sprintf(`lane=%q`, lane))
		require.Contains(t, backlog, `state="open"`)
		require.Contains(t, backlog, `state="closed", measurement="current"`)
		require.Contains(t, backlog, `timestamp(`)
		require.Contains(t, backlog, `> 0`)
		require.Contains(t, backlog, ` >= `)
		require.NotContains(t, backlog, `absent(`)
	}
	blind := promql("example-backlog-blind", "CRITICAL", "1", "60s")
	require.Contains(t, blind, `lane="ci"`)
	require.Contains(t, blind, `lane="other"`)
	require.Contains(t, blind, `absent(`)
	require.NotContains(t, blind, `state="open"`)
	eligible := time.Date(2026, time.January, 1, 0, 6, 0, 0, time.UTC).Unix()
	require.Contains(t, blind, fmt.Sprintf(`and on() (vector(time()) >= %d)`, eligible))
	alarm := m.Named(t, webhookIntakeTestAlertPolicy, "example-backlog-blind")
	require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, evaluator))

	warning := promql("example-backlog-unreconciled", "WARNING", "2", "0s")
	require.Contains(t, warning, `measurement="unreconciled"`)
	require.Contains(t, warning, `measurement="current"`)
	require.Contains(t, warning, `lane="ci"`)
	require.Contains(t, warning, `lane="other"`)

	for _, route := range []struct{ subscription, policy, channel string }{
		{"example-ci", "example-ci-native-backlog", "2"},
		{"example-other", "example-other-native-backlog", "2"},
		{"example-failed", "example-failed-backlog", "3"},
	} {
		subscription := m.Named(t, webhookIntakeTestSubscription, route.subscription)
		alarm := m.Named(t, webhookIntakeTestAlertPolicy, route.policy)
		require.Equal(t, "WARNING", alarm.Inputs["severity"].StringValue())
		channels := alarm.Inputs["notificationChannels"].ArrayValue()
		require.Len(t, channels, 1)
		require.Equal(t, "projects/"+project+"/notificationChannels/"+route.channel, channels[0].StringValue())
		condition := alarm.Inputs["conditions"].ArrayValue()[0].ObjectValue()["conditionThreshold"].ObjectValue()
		require.Contains(t, condition["filter"].StringValue(), `metric.type = "pubsub.googleapis.com/subscription/num_undelivered_messages"`)
		require.Contains(t, condition["filter"].StringValue(), `resource.labels.subscription_id = "`+subscription.Name+`-subscriptions-physical"`)
		require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, subscription))
	}
}
