package aws

import (
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// runningTaskAlarmMinutes is the no-running-task alarm's window, in one-minute periods, each of
// which must breach. A tailnet deployment stops the service's one task before it starts the next:
// in the sandbox the new task started 97 to 103 s after the old one began to stop, and ECS still
// reported the service's CPU in every minute of it, since it reports a task until the task has
// stopped. Three minutes stays OK through a deployment. CloudWatch waits for late data before it
// counts the latest minutes as missing, so with no task at all the sandbox's alarm went to ALARM
// about ten minutes after the last sample.
const runningTaskAlarmMinutes = 3

// noRunningTaskAlarm is the arguments of a one-task service's no-running-task alarm, named name: the
// service's AWS/ECS CPUUtilization sample count, which ECS reports each minute a task of the service
// runs and not at all while none does, below one, missing data counted as breaching, for
// runningTaskAlarmMinutes minutes in a row. ECS's cluster and service metrics cost nothing.
func noRunningTaskAlarm(name, description string, cluster, service pulumi.StringOutput) *cloudwatch.MetricAlarmArgs {
	return &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(name), AlarmDescription: pulumi.String(description),
		Namespace: pulumi.String("AWS/ECS"), MetricName: pulumi.String("CPUUtilization"),
		Dimensions: pulumi.StringMap{"ClusterName": cluster.ApplyT(clusterNameOf).(pulumi.StringOutput), "ServiceName": service},
		Statistic:  pulumi.String("SampleCount"), Period: pulumi.Int(60),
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

// runningTaskAlarmDescription is the alarm's description for what, the service's one task, whose
// logs are in logGroup.
func runningTaskAlarmDescription(what, logGroup string) string {
	return what + " has run no task for at least 3 minutes: ECS reports the service's CPU each minute a task of it runs, and reported none (missing data counts as breaching). " +
		"A deployment stops the one task before it starts the next, which takes about 2 minutes, so this alarm waits that out. " +
		"Read the service events and the stopped task's stoppedReason, then " + logGroup + "."
}
