package aws

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"regexp"
	"strconv"
	"strings"
	"testing"

	sdkaws "github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
)

const intakeTestPager = "arn:aws:sns:us-west-2:000000000000:page"
const intakeTestWarning = "arn:aws:sns:us-west-2:000000000000:warning"
const intakeTestFailed = "arn:aws:sns:us-west-2:000000000000:failed"
const intakeTestALB = "app/intake-public/1234567890123456"
const intakeTestTargets = "targetgroup/intake-receiver/6543210987654321"

type intakeAlarmMonitor struct {
	alarms  chan pulumi.MockResourceArgs
	filters chan resource.PropertyMap
}

func (m intakeAlarmMonitor) NewResource(args pulumi.MockResourceArgs) (string, resource.PropertyMap, error) {
	switch args.TypeToken {
	case "aws:sqs/queue:Queue":
		name := map[string]string{"intake-ci": "check-runs", "intake-other": "push-and-slack", "intake-failed": "discarded-deliveries"}[args.Name]
		return "https://sqs.example/000000000000/" + name, resource.PropertyMap{
			"arn":  resource.NewProperty("arn:aws:sqs:us-west-2:000000000000:" + name),
			"name": resource.NewProperty(name),
			"url":  resource.NewProperty("https://sqs.example/000000000000/" + name),
		}, nil
	case "aws:cloudwatch/metricAlarm:MetricAlarm":
		m.alarms <- args
	case "aws:cloudwatch/logMetricFilter:LogMetricFilter":
		m.filters <- args.Inputs
	case "aws:cloudwatch/logGroup:LogGroup":
		args.Inputs["arn"] = resource.NewProperty("arn:aws:logs:us-west-2:000000000000:log-group:" + args.Inputs["name"].StringValue())
		return args.Name + "-id", args.Inputs, nil
	case "aws:lb/loadBalancer:LoadBalancer":
		args.Inputs["arnSuffix"] = resource.NewProperty(intakeTestALB)
		args.Inputs["dnsName"] = resource.NewProperty("intake.example.com")
	case "aws:lb/targetGroup:TargetGroup":
		args.Inputs["arnSuffix"] = resource.NewProperty(intakeTestTargets)
	}
	args.Inputs["name"] = resource.NewProperty(args.Name + "-physical")
	args.Inputs["arn"] = resource.NewProperty("arn:aws:service:us-west-2:000000000000:resource/" + args.Name)
	return args.Name + "-id", args.Inputs, nil
}

func (m intakeAlarmMonitor) Call(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	switch args.Token {
	case "aws:index/getRegion:getRegion":
		return resource.PropertyMap{"region": resource.NewProperty("us-west-2")}, nil
	case "aws:index/getPartition:getPartition":
		return resource.PropertyMap{"partition": resource.NewProperty("aws"), "dnsSuffix": resource.NewProperty("amazonaws.com")}, nil
	case "aws:iam/getRole:getRole":
		return resource.PropertyMap{"arn": resource.NewProperty("arn:aws:iam::000000000000:role/" + args.Args["name"].StringValue())}, nil
	default:
		return args.Args, nil
	}
}

func registerIntakeAlarms(t *testing.T) map[string]resource.PropertyMap {
	t.Helper()
	m := intakeAlarmMonitor{
		alarms: make(chan pulumi.MockResourceArgs, 8), filters: make(chan resource.PropertyMap, 8),
	}
	err := pulumi.RunErr(func(ctx *pulumi.Context) error {
		provider, err := sdkaws.NewProvider(ctx, "fixture-aws", &sdkaws.ProviderArgs{Region: pulumi.String("us-west-2")})
		if err != nil {
			return err
		}
		_, err = NewWebhookIntake(ctx, "intake", &WebhookIntakeArgs{
			Image:                  "000000000000.dkr.ecr.us-west-2.amazonaws.com/example/receiver@sha256:" + strings.Repeat("a", 64),
			Hostname:               "intake.example.com",
			CertificateArn:         pulumi.String("arn:aws:acm:us-west-2:000000000000:certificate/fixture"),
			VpcId:                  pulumi.String("vpc-intake"),
			PublicSubnetIds:        pulumi.StringArray{pulumi.String("subnet-edge")},
			SubnetIds:              pulumi.StringArray{pulumi.String("subnet-task")},
			ClusterArn:             pulumi.String("arn:aws:ecs:us-west-2:000000000000:cluster/fixture"),
			GitHubWebhookSecretArn: pulumi.String("arn:aws:secretsmanager:us-west-2:000000000000:secret:fixture/github-abcdef"),
			SlackSigningSecretArn:  pulumi.String("arn:aws:secretsmanager:us-west-2:000000000000:secret:fixture/slack-uvwxyz"),
			ListenerRoleName:       pulumi.String("fixture-listener"),
			ResendRoleName:         pulumi.String("fixture-resend"),
			ListenerServiceName:    pulumi.String("listener"),
			ListenerLogGroupName:   pulumi.String("/ecs/fixture-listener"),
			PagerTopicArn:          pulumi.String(intakeTestPager),
			WarningTopicArn:        pulumi.String(intakeTestWarning),
			FailedTopicArn:         pulumi.String(intakeTestFailed),
		}, pulumi.Providers(provider))
		return err
	}, pulumi.WithMocks("p", "s", m))
	require.NoError(t, err)
	close(m.alarms)
	alarms := map[string]resource.PropertyMap{}
	for alarm := range m.alarms {
		require.NotContains(t, alarms, alarm.Name)
		alarms[alarm.Name] = alarm.Inputs
	}
	require.Len(t, alarms, 6)
	return alarms
}

func requireIntakeAlarm(t *testing.T, alarm resource.PropertyMap, threshold, minutes float64, comparison, destination string) {
	t.Helper()
	require.NotNil(t, alarm, "expected a registered CloudWatch alarm")
	require.Equal(t, minutes, alarm["evaluationPeriods"].NumberValue())
	require.Equal(t, minutes, alarm["datapointsToAlarm"].NumberValue())
	require.Equal(t, threshold, alarm["threshold"].NumberValue())
	require.Equal(t, comparison, alarm["comparisonOperator"].StringValue())
	require.Equal(t, "notBreaching", alarm["treatMissingData"].StringValue())
	require.Equal(t, []resource.PropertyValue{resource.NewProperty(destination)}, alarm["alarmActions"].ArrayValue())
}

func readIntakeAlarmQueries(t *testing.T, alarm resource.PropertyMap, namespace, statistic string) (map[string]resource.PropertyMap, string) {
	t.Helper()
	require.True(t, alarm["metricQueries"].IsArray())
	metrics := map[string]resource.PropertyMap{}
	var expression string
	for _, query := range alarm["metricQueries"].ArrayValue() {
		q := query.ObjectValue()
		if q["returnData"].BoolValue() {
			require.NotEmpty(t, q["id"].StringValue())
			require.Equal(t, float64(60), q["period"].NumberValue())
			require.Empty(t, expression, "only one query can drive the alarm")
			expression = q["expression"].StringValue()
			continue
		}
		metric := q["metric"].ObjectValue()
		require.Equal(t, namespace, metric["namespace"].StringValue())
		require.Equal(t, statistic, metric["stat"].StringValue())
		require.Equal(t, float64(60), metric["period"].NumberValue())
		name := metric["metricName"].StringValue()
		require.NotContains(t, metrics, name)
		metrics[name] = q
	}
	require.Len(t, metrics, 2)
	require.NotEmpty(t, expression)
	return metrics, expression
}

func requireIntakeCount(t *testing.T, expression, firstID, secondID string, graceSeconds, first, second, want int) {
	t.Helper()
	require.NotEmpty(t, firstID)
	require.NotEmpty(t, secondID)
	require.NotEqual(t, firstID, secondID)
	files := token.NewFileSet()
	parsed, err := parser.ParseExprFrom(files, "CloudWatch expression", expression, 0)
	require.NoError(t, err)
	file := files.File(parsed.Pos())
	text := func(node ast.Node) string {
		return expression[file.Offset(node.Pos()):file.Offset(node.End())]
	}
	window, ok := parsed.(*ast.CallExpr)
	require.True(t, ok, "the alarm must omit minutes still in the publication grace period")
	require.Equal(t, "IF", text(window.Fun))
	require.Len(t, window.Args, 2, "the grace period must produce missing points")
	gate, count := window.Args[0], window.Args[1]
	clock := `EPOCH\(\s*(?:` + regexp.QuoteMeta(firstID) + `|` + regexp.QuoteMeta(secondID) + `)\s*\)`
	timestamp := regexp.MustCompile(clock)
	newest := regexp.MustCompile(`MAX\(\s*` + clock + `\s*\)`)
	condition := text(gate)
	require.Regexp(t, newest, condition)
	const newestTime = 600
	cutoff := newestTime - graceSeconds
	for _, minute := range []struct {
		time int
		want string
	}{
		{cutoff - 60, "true"},
		{cutoff, "true"},
		{cutoff + 60, "false"},
		{newestTime, "false"},
	} {
		numeric := timestamp.ReplaceAllString(newest.ReplaceAllString(condition, strconv.Itoa(newestTime)), strconv.Itoa(minute.time))
		requireIntakeMath(t, numeric, minute.want)
	}

	fill := regexp.MustCompile(`\bFILL\(\s*([a-z][a-z0-9_]*)\s*,\s*0\s*\)`)
	inputs := map[string]int{firstID: first, secondID: second}
	arithmetic := fill.ReplaceAllStringFunc(text(count), func(call string) string {
		value, ok := inputs[fill.FindStringSubmatch(call)[1]]
		require.True(t, ok, "unexpected metric in count expression %q", call)
		return strconv.Itoa(value)
	})
	requireIntakeMath(t, arithmetic, strconv.Itoa(want))
}

func requireIntakeMath(t *testing.T, expression, want string) {
	t.Helper()
	actual, err := types.Eval(token.NewFileSet(), nil, token.NoPos, expression)
	require.NoError(t, err)
	require.NotNil(t, actual.Value)
	require.Equal(t, want, actual.Value.ExactString(), expression)
}

func TestWebhookIntakeBacklogAlarmRoutes(t *testing.T) {
	alarms := registerIntakeAlarms(t)
	for _, lane := range []struct {
		alarm, queue, destination, statistic string
		threshold, minutes                   float64
		graceSeconds                         int
	}{
		{"intake-ci-backlog", "check-runs", intakeTestPager, "Minimum", 1000, 5, 180},
		{"intake-other-backlog", "push-and-slack", intakeTestPager, "Minimum", 20, 5, 180},
		{"intake-failed-backlog", "discarded-deliveries", intakeTestFailed, "Maximum", 0, 1, 120},
	} {
		t.Run(lane.queue, func(t *testing.T) {
			alarm := alarms[lane.alarm]
			requireIntakeAlarm(t, alarm, lane.threshold, lane.minutes, "GreaterThanThreshold", lane.destination)
			metrics, expression := readIntakeAlarmQueries(t, alarm, "AWS/SQS", lane.statistic)
			for _, q := range metrics {
				require.Equal(t, resource.PropertyMap{"QueueName": resource.NewProperty(lane.queue)},
					q["metric"].ObjectValue()["dimensions"].ObjectValue())
			}
			require.Contains(t, metrics, "ApproximateNumberOfMessagesVisible")
			require.Contains(t, metrics, "ApproximateNumberOfMessagesNotVisible")
			visible := metrics["ApproximateNumberOfMessagesVisible"]["id"].StringValue()
			inflight := metrics["ApproximateNumberOfMessagesNotVisible"]["id"].StringValue()
			requireIntakeCount(t, expression, visible, inflight, lane.graceSeconds, 17, 8, 25)
			requireIntakeCount(t, expression, visible, inflight, lane.graceSeconds, 0, 25, 25)
		})
	}
	requireIntakeAlarm(t, alarms["intake-hour-failure"], 1, 1, "GreaterThanOrEqualToThreshold", intakeTestWarning)
	requireIntakeAlarm(t, alarms["intake-listener-crashes"], 3, 1, "GreaterThanOrEqualToThreshold", intakeTestPager)
}

func TestWebhookIntakeRefusalAlarmCountsBoth5xxSources(t *testing.T) {
	alarm := registerIntakeAlarms(t)["intake-refusals"]
	requireIntakeAlarm(t, alarm, 0, 5, "GreaterThanThreshold", intakeTestPager)
	metrics, expression := readIntakeAlarmQueries(t, alarm, "AWS/ApplicationELB", "Sum")
	require.Contains(t, metrics, "HTTPCode_ELB_5XX_Count")
	require.Contains(t, metrics, "HTTPCode_Target_5XX_Count")
	front := metrics["HTTPCode_ELB_5XX_Count"]
	targets := metrics["HTTPCode_Target_5XX_Count"]
	require.Equal(t, resource.PropertyMap{"LoadBalancer": resource.NewProperty(intakeTestALB)},
		front["metric"].ObjectValue()["dimensions"].ObjectValue())
	require.Equal(t, resource.PropertyMap{
		"LoadBalancer": resource.NewProperty(intakeTestALB), "TargetGroup": resource.NewProperty(intakeTestTargets),
	}, targets["metric"].ObjectValue()["dimensions"].ObjectValue())
	targetID, frontID := targets["id"].StringValue(), front["id"].StringValue()
	requireIntakeCount(t, expression, targetID, frontID, 180, 4, 0, 4)
	requireIntakeCount(t, expression, targetID, frontID, 180, 0, 7, 7)
}

func TestWebhookIntakeCrashAlarmCountsDistinctTasks(t *testing.T) {
	m := intakeAlarmMonitor{
		alarms: make(chan pulumi.MockResourceArgs, 4), filters: make(chan resource.PropertyMap, 4),
	}
	err := pulumi.RunErr(func(ctx *pulumi.Context) error {
		return newIntakeCrashAlarm(ctx, "fixture", "Envoy/Diagnostics/DistinctCrashes",
			pulumi.String("arn:aws:ecs:us-west-2:000000000000:cluster/fixture"), pulumi.String("listener"),
			pulumi.String("arn:aws:sns:us-west-2:000000000000:page"), nil, nil)
	}, pulumi.WithMocks("p", "s", m))
	require.NoError(t, err)
	require.Len(t, m.filters, 1)
	require.Len(t, m.alarms, 1)

	alarm := (<-m.alarms).Inputs
	requireIntakeAlarm(t, alarm, 3, 1, "GreaterThanOrEqualToThreshold", intakeTestPager)
	require.True(t, alarm["metricQueries"].IsArray(), "the alarm must count distinct task series instead of summing stop events")
	queries := alarm["metricQueries"].ArrayValue()
	require.Len(t, queries, 2)
	var perTask, total resource.PropertyMap
	for _, query := range queries {
		q := query.ObjectValue()
		require.Equal(t, float64(3600), q["period"].NumberValue())
		if q["returnData"].BoolValue() {
			total = q
		} else {
			perTask = q
		}
	}
	require.NotNil(t, perTask)
	require.NotNil(t, total)
	transformation := (<-m.filters)["metricTransformation"].ObjectValue()
	require.Equal(t, "Envoy/Diagnostics/DistinctCrashes", transformation["namespace"].StringValue())
	require.Equal(t, "1", transformation["value"].StringValue())
	dimensions := transformation["dimensions"].ObjectValue()
	require.Len(t, dimensions, 1, "SCHEMA expects exactly the task identity dimension")
	require.True(t, transformation["defaultValue"].IsNull(), "CloudWatch Logs does not allow a default with dimensions")

	perTaskID := perTask["id"].StringValue()
	require.NotEmpty(t, perTaskID)
	require.NotEmpty(t, total["id"].StringValue())
	require.NotEqual(t, perTaskID, total["id"].StringValue())
	query := perTask["expression"].StringValue()
	namespace := regexp.QuoteMeta(strconv.Quote(transformation["namespace"].StringValue()))
	for dimension, field := range dimensions {
		require.Equal(t, "$.detail.taskArn", field.StringValue())
		column := regexp.QuoteMeta(string(dimension))
		require.Regexp(t, `(?i)\bFROM\s+SCHEMA\s*\(\s*`+namespace+`\s*,\s*`+column+`\s*\)`, query)
		require.Regexp(t, `(?i)\bGROUP\s+BY\s+`+column+`\s*$`, query)
	}
	perTaskMaximum := regexp.MustCompile(`(?i)^\s*SELECT\s+MAX\s*\(\s*` + regexp.QuoteMeta(transformation["name"].StringValue()) + `\s*\)`)
	if !perTaskMaximum.MatchString(query) {
		t.Errorf("crash metric query must take one maximum per task, got %q", query)
	}
	require.Regexp(t, `^\s*SUM\s*\(\s*`+regexp.QuoteMeta(perTaskID)+`\s*\)\s*$`, total["expression"].StringValue())
}
