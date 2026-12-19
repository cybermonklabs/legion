package aws

import (
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// runningTaskAlarmMinutes is the no-running-task alarm's window, in one-minute periods, each of
// which must breach. The window is longer than a measured tailnet deployment gap.
const runningTaskAlarmMinutes = 3

// noRunningTaskAlarm alarms on a service's AWS/ECS CPUUtilization sample count. FILL converts
// missing minutes into zeros for the expression; missing expression data also counts as breaching.
func noRunningTaskAlarm(name string, description pulumi.StringPtrInput, cluster, service pulumi.StringOutput) *cloudwatch.MetricAlarmArgs {
	return &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(name), AlarmDescription: description,
		MetricQueries: cloudwatch.MetricAlarmMetricQueryArray{
			cloudwatch.MetricAlarmMetricQueryArgs{Id: pulumi.String("e1"), Expression: pulumi.String("FILL(m1, 0)"), ReturnData: pulumi.Bool(true)},
			cloudwatch.MetricAlarmMetricQueryArgs{Id: pulumi.String("m1"), ReturnData: pulumi.Bool(false),
				Metric: cloudwatch.MetricAlarmMetricQueryMetricArgs{
					Namespace: pulumi.String("AWS/ECS"), MetricName: pulumi.String("CPUUtilization"),
					Dimensions: pulumi.StringMap{"ClusterName": cluster.ApplyT(clusterNameOf).(pulumi.StringOutput), "ServiceName": service},
					Stat:       pulumi.String("SampleCount"), Period: pulumi.Int(60),
				}},
		},
		EvaluationPeriods: pulumi.Int(runningTaskAlarmMinutes), DatapointsToAlarm: pulumi.Int(runningTaskAlarmMinutes),
		Threshold: pulumi.Float64(1), ComparisonOperator: pulumi.String("LessThanThreshold"), TreatMissingData: pulumi.String("breaching"),
	}
}

// clusterNameOf is the name of the cluster arn names, arn:aws:ecs:<region>:<account>:cluster/<name>,
// or arn itself when it is a name, which an ECS service also takes.
func clusterNameOf(arn string) string {
	if _, name, ok := strings.Cut(arn, ":cluster/"); ok {
		return name
	}
	return arn
}

// runningTaskAlarmDescription names what, the service's task, and logGroup, its logs. Dispatch can
// hold its service back with startService; its alarm is then created when the service starts.
func runningTaskAlarmDescription(what, logGroup string, canHoldBack bool) string {
	description := what + " ran no task: FILL treats missing ECS CPU samples as zero. " +
		"In a sandbox the alarm paged about 6 minutes after the last task stops, sometimes after the task has already resumed; an OK action follows when metrics return. " +
		"At first apply, the alarm can page before the service has samples and clear once its task runs and metrics arrive."
	if canHoldBack {
		description += " An apply turning startService from false to true can likewise page before samples arrive and clear once a task runs."
	}
	return description + " Read the service events and the stopped task's stoppedReason, then " + logGroup + "."
}
