package aws

import (
	"strings"
	"unicode/utf8"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

type dispatchAlarmLogGroup struct {
	name                    string
	logs                    *cloudwatch.LogGroup
	reportsSearchCoverage   bool
	writesBrokerCallerToken bool
}

func (b *dispatchBuild) newLogAlarms(groups []dispatchAlarmLogGroup) error {
	if len(groups) == 0 {
		return nil
	}
	for _, signal := range rendering.DispatchErrorLogSignals {
		if err := b.registerLogAlarm(signal, groups, "", 0); err != nil {
			return err
		}
	}
	var coverageGroups []dispatchAlarmLogGroup
	for _, group := range groups {
		if group.reportsSearchCoverage {
			coverageGroups = append(coverageGroups, group)
		}
		if group.writesBrokerCallerToken {
			if err := b.registerLogAlarm(rendering.DispatchBrokerCallerLogSignal, []dispatchAlarmLogGroup{group}, group.name, 2); err != nil {
				return err
			}
		}
	}
	if len(coverageGroups) > 0 {
		return b.registerLogAlarm(rendering.DispatchSearchCoverageLogSignal, coverageGroups, "", 4)
	}
	return nil
}

func (b *dispatchBuild) registerLogAlarm(signal rendering.LogSignal, groups []dispatchAlarmLogGroup, scope string, missingPeriods int) error {
	s := b.s
	part := signal.AlarmKey()
	metricName := signal.MetricName()
	if scope != "" {
		part = scope + "-" + part
		metricName += "-" + scope
	}
	var logNames pulumi.StringArray
	for _, group := range groups {
		prefix := s.name
		if group.name != "" {
			prefix = s.logical(group.name)
		}
		logNames = append(logNames, group.logs.Name)
		for _, filter := range signal.MetricFilters(prefix, s.metricNamespace) {
			filter.MetricName = metricName
			opts := b.child
			if filter.LogicalName == s.logical("index-build-failed-filter") {
				retiredSubjectFilter := pulumi.String(s.logical("stream-subject-dropped-filter"))
				aliases := []pulumi.Alias{{Name: retiredSubjectFilter}}
				if b.args.Adopt {
					aliases = append(aliases, pulumi.Alias{Name: retiredSubjectFilter, NoParent: pulumi.Bool(true)})
				}
				opts = withOpts(opts, pulumi.Aliases(aliases), pulumi.DeleteBeforeReplace(true))
			}
			if err := newMetricFilter(b.ctx, filter, group.logs.Name, opts); err != nil {
				return err
			}
		}
	}
	description := logNames.ToStringArrayOutput().ApplyT(func(names []string) string {
		text := signal.Description(strings.Join(names, ", "))
		if utf8.RuneCountInString(text) > rendering.MaxAlarmDescription {
			return signal.Description("the CloudWatch log groups whose metric filters publish " + metricName)
		}
		return text
	}).(pulumi.StringOutput)
	alarm := &cloudwatch.MetricAlarmArgs{
		Name: pulumi.String(s.physical(part)), AlarmDescription: description,
		Namespace: pulumi.String(s.metricNamespace), MetricName: pulumi.String(metricName), Statistic: pulumi.String("Sum"),
		Period: pulumi.Int(300), EvaluationPeriods: pulumi.Int(1), Threshold: pulumi.Float64(1),
		ComparisonOperator: pulumi.String("GreaterThanOrEqualToThreshold"), TreatMissingData: pulumi.String("notBreaching"),
	}
	if missingPeriods > 0 {
		alarm.Period = pulumi.Int(900)
		alarm.EvaluationPeriods = pulumi.Int(missingPeriods)
		alarm.DatapointsToAlarm = pulumi.Int(missingPeriods)
		alarm.ComparisonOperator = pulumi.String("LessThanThreshold")
		alarm.TreatMissingData = pulumi.String("breaching")
	}
	return b.alarm(part, alarm)
}
