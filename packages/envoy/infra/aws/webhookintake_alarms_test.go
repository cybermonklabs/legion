package aws

import (
	"regexp"
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/sqs"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
)

type intakeBacklogMonitor struct {
	alarms chan resource.PropertyMap
}

func (m intakeBacklogMonitor) NewResource(args pulumi.MockResourceArgs) (string, resource.PropertyMap, error) {
	switch args.TypeToken {
	case "aws:sqs/queue:Queue":
		return "https://sqs.example/000000000000/actual-work-queue", resource.PropertyMap{"name": resource.NewProperty("actual-work-queue")}, nil
	case "aws:cloudwatch/metricAlarm:MetricAlarm":
		m.alarms <- args.Inputs
	}
	return args.Name + "-id", args.Inputs, nil
}

func (m intakeBacklogMonitor) Call(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	return args.Args, nil
}

func TestWebhookIntakeBacklogIncludesInFlightForFiveMinutes(t *testing.T) {
	m := intakeBacklogMonitor{alarms: make(chan resource.PropertyMap, 4)}
	err := pulumi.RunErr(func(ctx *pulumi.Context) error {
		queue, err := sqs.NewQueue(ctx, "work", nil)
		if err != nil {
			return err
		}
		return newIntakeBacklogAlarm(ctx, "work-backlog", queue.Name, 20, 5, pulumi.String("arn:aws:sns:us-west-2:000000000000:page"), nil, nil)
	}, pulumi.WithMocks("p", "s", m))
	require.NoError(t, err)
	require.Len(t, m.alarms, 1, "the work queue must have a backlog alarm")
	alarm := <-m.alarms
	require.Equal(t, float64(5), alarm["evaluationPeriods"].NumberValue())
	require.Equal(t, float64(5), alarm["datapointsToAlarm"].NumberValue())
	require.Equal(t, float64(20), alarm["threshold"].NumberValue())
	require.Equal(t, "GreaterThanThreshold", alarm["comparisonOperator"].StringValue())
	var expression string
	metricIDs := map[string]string{}
	require.True(t, alarm["metricQueries"].IsArray(), "the alarm must measure both visible and in-flight messages")
	for _, query := range alarm["metricQueries"].ArrayValue() {
		q := query.ObjectValue()
		if q["returnData"].BoolValue() {
			expression = q["expression"].StringValue()
			continue
		}
		metric := q["metric"].ObjectValue()
		require.Equal(t, "actual-work-queue", metric["dimensions"].ObjectValue()["QueueName"].StringValue())
		require.Equal(t, float64(60), metric["period"].NumberValue())
		metricIDs[metric["metricName"].StringValue()] = q["id"].StringValue()
	}
	require.Len(t, metricIDs, 2)
	visible := metricIDs["ApproximateNumberOfMessagesVisible"]
	inFlight := metricIDs["ApproximateNumberOfMessagesNotVisible"]
	require.NotEmpty(t, visible)
	require.NotEmpty(t, inFlight)
	require.NotEqual(t, visible, inFlight)
	require.ElementsMatch(t, []string{visible, inFlight}, regexp.MustCompile(`[a-z][a-z0-9_]*`).FindAllString(expression, -1))
	require.Contains(t, expression, "+", "the alarm must add visible and in-flight messages")
}
