package aws_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// runningTaskRun is one run of a component on a tailnet: its children, the running-task alarm's
// and the service's logical names, and the topic the alarm pages.
type runningTaskRun struct {
	children              map[string]pulumitest.Registration
	alarm, service, topic string
}

// The cluster the runs name, as ECS writes a cluster's ARN.
const namedClusterArn = "arn:aws:ecs:us-west-2:000000000000:cluster/example-cluster"

// runRunningTask runs component on a tailnet with its alarm topic and its cluster named.
func runRunningTask(t *testing.T, component string) runningTaskRun {
	t.Helper()
	if component == "dispatch" {
		args := minimalDispatchArgs()
		args.AlarmTopicArn, args.ClusterArn = pulumi.String(alarmTopicArn), pulumi.String(namedClusterArn)
		children, err := runDefaultDispatch(t, args)
		require.NoError(t, err)
		return runningTaskRun{children, "dispatch-no-running-task", "dispatch-service", alarmTopicArn}
	}
	args := minimalBrokerArgs()
	args.AlarmTopicArn, args.ClusterArn = pulumi.String(alarmTopicArn), pulumi.String(namedClusterArn)
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	return runningTaskRun{children, "agent-secrets-no-running-task", "agent-secrets-broker-service", alarmTopicArn}
}

// Both tailnet services alarm on FILL of their one-minute CPU sample count, with three breaching
// periods and the topic as both alarm and OK action.
func TestRunningTaskAlarmFillsMissingMinutesWithZero(t *testing.T) {
	for _, component := range []string{"dispatch", "broker"} {
		t.Run(component, func(t *testing.T) {
			run := runRunningTask(t, component)
			requireRegistered(t, run.children, metricAlarmType, run.alarm)
			alarm := inputsOf(t, run.children, run.alarm)
			require.Equal(t, 1.0, alarm["threshold"])
			require.Equal(t, "LessThanThreshold", alarm["comparisonOperator"])
			require.Equal(t, 3.0, alarm["evaluationPeriods"])
			require.Equal(t, 3.0, alarm["datapointsToAlarm"])
			require.Equal(t, "breaching", alarm["treatMissingData"])
			require.Equal(t, []any{run.topic}, alarm["alarmActions"])
			require.Equal(t, []any{run.topic}, alarm["okActions"])
			require.Contains(t, alarm, "metricQueries")
			queries := alarm["metricQueries"].([]any)
			require.Len(t, queries, 2)
			require.Equal(t, map[string]any{"id": "e1", "expression": "FILL(m1, 0)", "returnData": true}, queries[0])
			require.Equal(t, map[string]any{
				"id": "m1", "returnData": false,
				"metric": map[string]any{
					"namespace": "AWS/ECS", "metricName": "CPUUtilization", "stat": "SampleCount", "period": 60.0,
					"dimensions": map[string]any{"ClusterName": "example-cluster", "ServiceName": run.service},
				},
			}, queries[1])
			for _, field := range []string{"metricName", "namespace", "statistic", "period", "dimensions"} {
				require.NotContains(t, alarm, field)
			}
		})
	}
}

func TestRunningTaskAlarmDescriptionNamesDispatchService(t *testing.T) {
	m := defaultDispatchMocks(t)
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(args)
		if args.TypeToken == ecsServiceType {
			out["name"] = resource.NewProperty("dispatch-service-autonamed")
		}
		return id, out
	}
	require.NoError(t, runDispatch(t, m, minimalDispatchArgs(), false))
	alarm := inputsOf(t, componentChildren(t, m), "dispatch-no-running-task")
	require.Equal(t, "dispatch-service-autonamed",
		alarm["metricQueries"].([]any)[1].(map[string]any)["metric"].(map[string]any)["dimensions"].(map[string]any)["ServiceName"])
	description := alarm["alarmDescription"].(string)
	require.Contains(t, description, "dispatch-service-autonamed")
	require.Contains(t, description, "about 6 minutes after the last task stops")
	require.Contains(t, description, "after the task has already resumed")
	require.Contains(t, description, "first apply")
	require.Contains(t, description, "startService")
	require.Contains(t, description, "clear")
	require.Less(t, strings.Index(description, "about 6 minutes"), strings.Index(description, "first apply"))
	require.Less(t, strings.Index(description, "startService"), strings.Index(description, "Read the service events"))
}

func TestRunningTaskAlarmDescriptionExplainsFirstApplyForBroker(t *testing.T) {
	run := runRunningTask(t, "broker")
	description := inputsOf(t, run.children, run.alarm)["alarmDescription"].(string)
	require.Contains(t, description, "first apply")
	require.Contains(t, description, "about 6 minutes after the last task stops")
	require.Contains(t, description, "after the task has already resumed")
	require.NotContains(t, description, "startService")
	require.Less(t, strings.Index(description, "about 6 minutes"), strings.Index(description, "first apply"))
	require.Contains(t, description, "clear")
}

// If the expression itself reports no data, the alarm treats it as breaching.
func TestRunningTaskAlarmTreatsMissingDataAsBreaching(t *testing.T) {
	for _, component := range []string{"dispatch", "broker"} {
		t.Run(component, func(t *testing.T) {
			run := runRunningTask(t, component)
			require.Equal(t, "breaching", inputsOf(t, run.children, run.alarm)["treatMissingData"])
		})
	}
}

// The window requires all three one-minute periods to breach.
func TestRunningTaskAlarmWindow(t *testing.T) {
	for _, component := range []string{"dispatch", "broker"} {
		t.Run(component, func(t *testing.T) {
			run := runRunningTask(t, component)
			alarm := inputsOf(t, run.children, run.alarm)
			require.Equal(t, 3.0, alarm["evaluationPeriods"])
			require.Equal(t, 3.0, alarm["datapointsToAlarm"])
		})
	}
}

// The dimension is the cluster's name, the last part of its ARN, or the cluster input itself when
// it is a name.
func TestRunningTaskAlarmClusterName(t *testing.T) {
	require.Equal(t, "example-cluster", envoyaws.ClusterNameOf(namedClusterArn))
	require.Equal(t, "example-cluster", envoyaws.ClusterNameOf("example-cluster"))
}

// No running-task alarm where something else watches the task or there is no task to watch:
// behind a listener (its no-healthy-targets alarm) or the broker's load balancer, with
// startService false, and with runningTaskAlarm false, which keeps today's alarms.
func TestRunningTaskAlarmNone(t *testing.T) {
	off := false
	for _, row := range []struct {
		name  string
		run   func(t *testing.T) (map[string]pulumitest.Registration, error)
		alarm string
	}{
		{"dispatch behind a listener", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultDispatch(t, listenerDispatchArgs())
		}, "dispatch-no-running-task"},
		{"dispatch with startService false", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			args := minimalDispatchArgs()
			args.StartService = &off
			return runDefaultDispatch(t, args)
		}, "dispatch-no-running-task"},
		{"dispatch with runningTaskAlarm false", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			args := minimalDispatchArgs()
			args.RunningTaskAlarm = &off
			return runDefaultDispatch(t, args)
		}, "dispatch-no-running-task"},
		{"broker behind its load balancer", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			return runDefaultBroker(t, certificateBrokerArgs())
		}, "agent-secrets-no-running-task"},
		{"broker with runningTaskAlarm false", func(t *testing.T) (map[string]pulumitest.Registration, error) {
			args := minimalBrokerArgs()
			args.RunningTaskAlarm = &off
			return runDefaultBroker(t, args)
		}, "agent-secrets-no-running-task"},
	} {
		t.Run(row.name, func(t *testing.T) {
			children, err := row.run(t)
			require.NoError(t, err)
			require.NotContains(t, children, row.alarm)
		})
	}
}
