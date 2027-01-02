package aws

import (
	_ "embed"
	"fmt"
	"strconv"
	"time"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/sjawhar/envoy/infra/core"
)

//go:embed secretsbroker_metrics.sh
var brokerMetricsScript string

func (b *brokerBuild) metricsContainer(logGroup, region string) core.Object {
	name := b.s.logical("broker-metrics")
	return core.Object{
		{Key: "name", Value: name}, {Key: "image", Value: b.args.Image}, {Key: "essential", Value: false},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}}, {Key: "command", Value: []string{brokerMetricsScript}},
		{Key: "environment", Value: []core.Object{
			environment("BROKER_METRICS_URL", "http://127.0.0.1:"+strconv.Itoa(brokerMetricsPort)+"/metrics"),
			environment("BROKER_READINESS_URL", "http://127.0.0.1:"+strconv.Itoa(brokerPort)+"/healthz"),
			environment("BROKER_POLICY_AGE_LIMIT_SECONDS", strconv.Itoa(core.BrokerPolicyAgeLimitSeconds)),
			environment("BROKER_REFUSAL_EXCLUDED_CODES", core.BrokerRefusalExcludedCodes),
			environment("BROKER_PENDING_REFUSAL_CODE", core.BrokerPendingRefusalCode),
			environment("BROKER_METRIC_NAMESPACE_JSON", core.PyJSON(b.s.metricNamespace, core.PyJSONOptions{})),
			environment("BROKER_METRIC_ENVIRONMENT_JSON", core.PyJSON(b.s.environment, core.PyJSONOptions{})),
		}},
		{Key: "logConfiguration", Value: awslogs(logGroup, region, name)},
	}
}

func (b *brokerBuild) newMetricsAlarms() error {
	s := b.s
	failedAnswerAlarm := "broker-failed-answers"
	if b.args.Tailnet != nil {
		failedAnswerAlarm = "broker-5xx"
	}
	type metricAlarm struct {
		part, metric, statistic, operator, missing, description string
		threshold                                               int
		period, periods                                         int
	}
	const minute = int(time.Minute / time.Second)
	alarms := []metricAlarm{
		{"unservable-secrets", "UnservableSecrets", "Maximum", "GreaterThanOrEqualToThreshold", "notBreaching",
			"A broker replica reports an unservable secret or profile. See the policy-refused records for the name and reason.", core.BrokerUnservableMinimum, int(core.BrokerUnservableWindow / time.Second), 1},
		{"refusal-rate", "RefusedRequests", "Sum", "GreaterThanOrEqualToThreshold", "notBreaching",
			fmt.Sprintf("The broker refused at least %d private requests in %s, excluding pending requests and invalid proxy credentials. Review broker answer-refused records for the caller and reason.", core.BrokerRefusalMinimum, core.BrokerRefusalWindow),
			core.BrokerRefusalMinimum, int(core.BrokerRefusalWindow / time.Second), 1},
		{"pending-requests", "PendingRequests", "Sum", "GreaterThanOrEqualToThreshold", "notBreaching",
			"Private broker calls are repeatedly hitting requests that still await a decision. Review broker answer-refused records for REQUEST_PENDING.", core.BrokerPendingRefusalMinimum, int(core.BrokerPendingRefusalWindow / time.Second), 1},
		{failedAnswerAlarm, "FailedRequests", "Sum", "GreaterThanOrEqualToThreshold", "notBreaching",
			fmt.Sprintf("The broker recorded at least %d failed private answers in %s. Check the broker logs for the error and the dependency that caused it.", core.BrokerFailedAnswerMinimum, core.BrokerFailedAnswerWindow),
			core.BrokerFailedAnswerMinimum, int(core.BrokerFailedAnswerWindow / time.Second), 1},
		{"stale-policy", "PolicyFresh", "Minimum", "LessThanThreshold", "breaching",
			fmt.Sprintf("For three periods, a reporting broker replica had an unvalidated policy or a policy at least %d seconds old, or no policy sample was received. Check the policy refresh and the metrics collector.", core.BrokerPolicyAgeLimitSeconds), 1, minute, 3},
		{"broker-unavailable", "BrokerReady", "Maximum", "LessThanThreshold", "breaching",
			"No broker replica reports a successful readiness check for three minutes. Check the ECS service and database reachability.", 1, minute, 3},
	}
	if len(b.args.roleTokens()) != 0 {
		alarms = append(alarms, metricAlarm{
			"outbound-role-token-stale", roleTokenFreshMetric, "Minimum", "LessThanThreshold", "breaching",
			"An outbound AWS role token is missing or expired on at least one reporting broker replica, or no role token monitor is reporting. Check the token writer and AWS Security Token Service.", 1, minute, 3,
		})
	}
	for _, alarm := range alarms {
		if err := b.alarmOn(s.logical(alarm.part), "", &cloudwatch.MetricAlarmArgs{
			AlarmDescription: pulumi.String(alarm.description),
			Namespace:        pulumi.String(s.metricNamespace), MetricName: pulumi.String(alarm.metric),
			Dimensions: pulumi.StringMap{"Environment": pulumi.String(s.environment)},
			Statistic:  pulumi.String(alarm.statistic), Period: pulumi.Int(alarm.period), EvaluationPeriods: pulumi.Int(alarm.periods),
			DatapointsToAlarm: pulumi.Int(alarm.periods), Threshold: pulumi.Float64(alarm.threshold),
			ComparisonOperator: pulumi.String(alarm.operator), TreatMissingData: pulumi.String(alarm.missing),
		}, true); err != nil {
			return err
		}
	}
	return nil
}
