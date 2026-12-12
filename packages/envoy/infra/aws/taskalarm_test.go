package aws_test

import (
	"testing"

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

// A tailnet Dispatch and a tailnet broker run one task, which ECS stops before it starts the next,
// and nothing else watches it: <N>-no-running-task reads the service's AWS/ECS CPUUtilization
// sample count, which ECS reports each minute a task of the service runs, below one, paging and
// clearing on the alarm topic.
func TestRunningTaskAlarmWatchesTheService(t *testing.T) {
	for _, component := range []string{"dispatch", "broker"} {
		t.Run(component, func(t *testing.T) {
			run := runRunningTask(t, component)
			requireRegistered(t, run.children, metricAlarmType, run.alarm)
			alarm := inputsOf(t, run.children, run.alarm)
			for k, v := range map[string]any{
				"namespace": "AWS/ECS", "metricName": "CPUUtilization", "statistic": "SampleCount", "period": 60.0,
				"threshold": 1.0, "comparisonOperator": "LessThanThreshold",
				// The mocks name an auto-named service by its logical name.
				"dimensions":   map[string]any{"ClusterName": "example-cluster", "ServiceName": run.service},
				"alarmActions": []any{run.topic}, "okActions": []any{run.topic},
			} {
				require.Equal(t, v, alarm[k], k)
			}
		})
	}
}

// A minute no task runs reports nothing, so missing data is what the alarm pages on. Control: set
// the alarm's treatMissingData to notBreaching.
func TestRunningTaskAlarmTreatsMissingDataAsBreaching(t *testing.T) {
	for _, component := range []string{"dispatch", "broker"} {
		t.Run(component, func(t *testing.T) {
			run := runRunningTask(t, component)
			require.Equal(t, "breaching", inputsOf(t, run.children, run.alarm)["treatMissingData"])
		})
	}
}

// The window is three one-minute periods, all of them breaching: longer than the gap a tailnet
// deployment leaves with no task running (about 1.5 minutes from the old task's stop to the new
// task's start in the sandbox, which left no minute without a sample), and short enough to page a
// stopped service within minutes.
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
