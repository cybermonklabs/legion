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
	"time"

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

func requireIntakeAlarmRoute(t *testing.T, alarm resource.PropertyMap, destination string) {
	t.Helper()
	require.NotNil(t, alarm, "expected a registered CloudWatch alarm")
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

type intakeMinuteCount struct{ first, second int }

func intakeMetricDatapoints(t *testing.T, expression, firstID, secondID string, minutes []intakeMinuteCount) []float64 {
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
	newestTime := (len(minutes) - 1) * 60
	fill := regexp.MustCompile(`\bFILL\(\s*([a-z][a-z0-9_]*)\s*,\s*0\s*\)`)
	var datapoints []float64
	for minute, sample := range minutes {
		numeric := timestamp.ReplaceAllString(newest.ReplaceAllString(condition, strconv.Itoa(newestTime)), strconv.Itoa(minute*60))
		eligible, err := strconv.ParseBool(intakeMath(t, numeric))
		require.NoError(t, err)
		if !eligible {
			continue
		}
		inputs := map[string]int{firstID: sample.first, secondID: sample.second}
		arithmetic := fill.ReplaceAllStringFunc(text(count), func(call string) string {
			value, ok := inputs[fill.FindStringSubmatch(call)[1]]
			require.True(t, ok, "unexpected metric in count expression %q", call)
			return strconv.Itoa(value)
		})
		value, err := strconv.ParseFloat(intakeMath(t, arithmetic), 64)
		require.NoError(t, err)
		datapoints = append(datapoints, value)
	}
	return datapoints
}

func intakeMath(t *testing.T, expression string) string {
	t.Helper()
	actual, err := types.Eval(token.NewFileSet(), nil, token.NoPos, expression)
	require.NoError(t, err, expression)
	require.NotNil(t, actual.Value)
	return actual.Value.ExactString()
}

func intakeAlarmFires(t *testing.T, alarm resource.PropertyMap, datapoints []float64) bool {
	t.Helper()
	require.NotEmpty(t, datapoints, "the stimulus supplied no eligible alarm datapoints")
	periods := int(alarm["evaluationPeriods"].NumberValue())
	required := int(alarm["datapointsToAlarm"].NumberValue())
	require.Positive(t, periods)
	require.Positive(t, required)
	require.LessOrEqual(t, required, periods)
	threshold := alarm["threshold"].NumberValue()
	comparison := alarm["comparisonOperator"].StringValue()
	require.Contains(t, []string{"GreaterThanThreshold", "GreaterThanOrEqualToThreshold"}, comparison)
	breaches := 0
	for _, value := range datapoints[max(0, len(datapoints)-periods):] {
		if value > threshold || (value == threshold && comparison == "GreaterThanOrEqualToThreshold") {
			breaches++
		}
	}
	return breaches >= required
}

func TestWebhookIntakeBacklogAlarmRoutes(t *testing.T) {
	alarms := registerIntakeAlarms(t)
	for _, lane := range []struct {
		alarm, queue                  string
		breach, atLimit, heldForRetry intakeMinuteCount
	}{
		{"intake-ci-backlog", "check-runs", intakeMinuteCount{995, 6}, intakeMinuteCount{995, 5}, intakeMinuteCount{0, 1001}},
		{"intake-other-backlog", "push-and-slack", intakeMinuteCount{17, 4}, intakeMinuteCount{17, 3}, intakeMinuteCount{0, 21}},
	} {
		t.Run(lane.queue, func(t *testing.T) {
			alarm := alarms[lane.alarm]
			visible, inflight, expression := intakeBacklogMetrics(t, alarm, lane.queue, "Minimum")
			requireIntakeAlarmRoute(t, alarm, intakeTestPager)
			breach, atLimit, held := lane.breach, lane.atLimit, lane.heldForRetry
			for _, stimulus := range []struct {
				name    string
				earlier intakeMinuteCount
				streak  []intakeMinuteCount
				page    bool
			}{
				{"five full minutes", intakeMinuteCount{}, []intakeMinuteCount{breach, breach, breach, breach, breach}, true},
				{"all deliveries paused", intakeMinuteCount{}, []intakeMinuteCount{held, held, held, held, held}, true},
				{"four full minutes", intakeMinuteCount{}, []intakeMinuteCount{atLimit, breach, breach, breach, breach}, false},
				{"right at the limit", intakeMinuteCount{}, []intakeMinuteCount{atLimit, atLimit, atLimit, atLimit, atLimit}, false},
				{"five breaches split by a gap", breach, []intakeMinuteCount{breach, breach, {}, breach, breach}, false},
			} {
				t.Run(stimulus.name, func(t *testing.T) {
					minutes := append([]intakeMinuteCount{{}, stimulus.earlier}, stimulus.streak...)
					minutes = append(minutes, intakeMinuteCount{}, intakeMinuteCount{}, intakeMinuteCount{})
					datapoints := intakeMetricDatapoints(t, expression, visible, inflight, minutes)
					require.Equal(t, stimulus.page, intakeAlarmFires(t, alarm, datapoints), "evaluated %v", datapoints)
				})
			}
		})
	}

	failed := alarms["intake-failed-backlog"]
	visible, inflight, expression := intakeBacklogMetrics(t, failed, "discarded-deliveries", "Maximum")
	requireIntakeAlarmRoute(t, failed, intakeTestFailed)
	for _, single := range []intakeMinuteCount{{1, 0}, {0, 1}} {
		datapoints := intakeMetricDatapoints(t, expression, visible, inflight, []intakeMinuteCount{{}, single, {}, {}})
		require.True(t, intakeAlarmFires(t, failed, datapoints), "one failed delivery must send a notice, evaluated %v", datapoints)
	}
	empty := intakeMetricDatapoints(t, expression, visible, inflight, make([]intakeMinuteCount, 4))
	require.False(t, intakeAlarmFires(t, failed, empty), "an empty failed queue must stay quiet")

	warning := alarms["intake-hour-failure"]
	requireIntakeAlarmRoute(t, warning, intakeTestWarning)
	require.True(t, intakeAlarmFires(t, warning, []float64{0, 1}), "one delivery failing for an hour must send a warning")
	require.False(t, intakeAlarmFires(t, warning, []float64{0, 1, 0}), "an earlier warning must age out")
	requireIntakeAlarmRoute(t, alarms["intake-listener-crashes"], intakeTestPager)
}

func intakeBacklogMetrics(t *testing.T, alarm resource.PropertyMap, queue, statistic string) (visible, inflight, expression string) {
	t.Helper()
	metrics, expression := readIntakeAlarmQueries(t, alarm, "AWS/SQS", statistic)
	for _, q := range metrics {
		require.Equal(t, resource.PropertyMap{"QueueName": resource.NewProperty(queue)},
			q["metric"].ObjectValue()["dimensions"].ObjectValue())
	}
	require.Contains(t, metrics, "ApproximateNumberOfMessagesVisible")
	require.Contains(t, metrics, "ApproximateNumberOfMessagesNotVisible")
	return metrics["ApproximateNumberOfMessagesVisible"]["id"].StringValue(),
		metrics["ApproximateNumberOfMessagesNotVisible"]["id"].StringValue(), expression
}

func TestWebhookIntakeRefusalAlarmCountsBoth5xxSources(t *testing.T) {
	alarm := registerIntakeAlarms(t)["intake-refusals"]
	requireIntakeAlarmRoute(t, alarm, intakeTestPager)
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
	for _, source := range []struct {
		name       string
		one, burst intakeMinuteCount
	}{
		{"target", intakeMinuteCount{first: 1}, intakeMinuteCount{first: 4}},
		{"load balancer", intakeMinuteCount{second: 1}, intakeMinuteCount{second: 7}},
	} {
		t.Run(source.name, func(t *testing.T) {
			one, burst := source.one, source.burst
			for _, stimulus := range []struct {
				name   string
				streak []intakeMinuteCount
				page   bool
			}{
				{"four consecutive minutes", []intakeMinuteCount{one, one, one, one}, false},
				{"five consecutive minutes", []intakeMinuteCount{one, one, one, one, one}, true},
				{"five refusals split by a gap", []intakeMinuteCount{one, one, {}, one, one, one}, false},
				{"several refusals per minute", []intakeMinuteCount{burst, burst, burst, burst, burst}, true},
				{"a quiet minute among bursts", []intakeMinuteCount{burst, burst, {}, burst, burst}, false},
			} {
				t.Run(stimulus.name, func(t *testing.T) {
					minutes := append([]intakeMinuteCount{{}}, stimulus.streak...)
					minutes = append(minutes, intakeMinuteCount{}, intakeMinuteCount{}, intakeMinuteCount{})
					datapoints := intakeMetricDatapoints(t, expression, targetID, frontID, minutes)
					require.Equal(t, stimulus.page, intakeAlarmFires(t, alarm, datapoints), "evaluated %v", datapoints)
					last := stimulus.streak[len(stimulus.streak)-1]
					require.Equal(t, float64(last.first+last.second), datapoints[len(datapoints)-1])
				})
			}
		})
	}
}

func TestWebhookIntakeCrashAlarmCountsDistinctTasks(t *testing.T) {
	const namespace = "Envoy/Diagnostics/DistinctCrashes"
	m := intakeAlarmMonitor{
		alarms: make(chan pulumi.MockResourceArgs, 4), filters: make(chan resource.PropertyMap, 4),
	}
	err := pulumi.RunErr(func(ctx *pulumi.Context) error {
		return newIntakeCrashAlarm(ctx, "fixture", namespace,
			pulumi.String("arn:aws:ecs:us-west-2:000000000000:cluster/fixture"), pulumi.String("listener"),
			pulumi.String("arn:aws:sns:us-west-2:000000000000:page"), nil, nil)
	}, pulumi.WithMocks("p", "s", m))
	require.NoError(t, err)
	require.Len(t, m.filters, 1)
	require.Len(t, m.alarms, 1)

	alarm := (<-m.alarms).Inputs
	requireIntakeAlarmRoute(t, alarm, intakeTestPager)
	require.True(t, alarm["metricQueries"].IsArray(), "the alarm must count distinct task series instead of summing stop events")
	queries := alarm["metricQueries"].ArrayValue()
	require.Len(t, queries, 2)
	var perTask, total resource.PropertyMap
	for _, query := range queries {
		q := query.ObjectValue()
		if q["returnData"].BoolValue() {
			total = q
		} else {
			perTask = q
		}
	}
	require.NotNil(t, perTask)
	require.NotNil(t, total)
	period := time.Duration(perTask["period"].NumberValue()) * time.Second
	require.Positive(t, period)
	require.Equal(t, perTask["period"].NumberValue(), total["period"].NumberValue(), "the queries must use the same window")
	transformation := (<-m.filters)["metricTransformation"].ObjectValue()
	require.Equal(t, namespace, transformation["namespace"].StringValue())
	require.True(t, transformation["defaultValue"].IsNull(), "CloudWatch rejects a default on a dimensioned metric filter")
	require.NotEmpty(t, transformation["name"].StringValue())
	dimensions := transformation["dimensions"].ObjectValue()
	require.Len(t, dimensions, 1, "the metric and SCHEMA must share the same dimensions")
	increment, err := strconv.ParseFloat(transformation["value"].StringValue(), 64)
	require.NoError(t, err)

	perTaskID := perTask["id"].StringValue()
	require.NotEmpty(t, perTaskID)
	require.NotEmpty(t, total["id"].StringValue())
	require.NotEqual(t, perTaskID, total["id"].StringValue())
	query := perTask["expression"].StringValue()
	queryNamespace := regexp.QuoteMeta(strconv.Quote(namespace))
	metric := regexp.QuoteMeta(transformation["name"].StringValue())
	project := regexp.MustCompile(`(?i)^\s*SELECT\s+(MAX|SUM)\s*\(\s*` + metric + `\s*\)\s+FROM\s+SCHEMA\s*\(\s*` + queryNamespace + `\s*,\s*(\w+)\s*\)\s+GROUP\s+BY\s+(\w+)\s*$`)
	queryParts := project.FindStringSubmatch(query)
	require.Len(t, queryParts, 4, "crash query %q", query)
	require.Equal(t, queryParts[2], queryParts[3], "grouping column must be in the metric schema")
	dimension := dimensions[resource.PropertyKey(queryParts[2])]
	require.True(t, dimension.IsString(), "crash query groups by a dimension the filter does not publish")
	taskField := dimension.StringValue()
	combine := regexp.MustCompile(`^\s*(SUM|MAX)\s*\(\s*` + regexp.QuoteMeta(perTaskID) + `\s*\)\s*$`)
	totalParts := combine.FindStringSubmatch(total["expression"].StringValue())
	require.Len(t, totalParts, 2, "the final query must use the per-task series")
	aggregate := func(operator string, previous, value float64) float64 {
		if strings.EqualFold(operator, "MAX") {
			return max(previous, value)
		}
		return previous + value
	}

	type stop struct {
		task string
		at   time.Duration
	}
	stops := []stop{{"a", 0}, {"a", time.Second}, {"a", 2 * time.Second}, {"b", 59 * time.Minute}}
	for _, stimulus := range []struct {
		name     string
		at       time.Duration
		want     float64
		page     bool
		addThird bool
	}{
		{"repeated reports for the same task", 59 * time.Minute, 2, false, false},
		{"third task just inside the hour", time.Hour - time.Second, 3, true, true},
		{"third task after the first has aged out", time.Hour + 3*time.Second, 2, false, true},
	} {
		t.Run(stimulus.name, func(t *testing.T) {
			samples := stops
			if stimulus.addThird {
				samples = append(samples, stop{"c", stimulus.at})
			}
			tasks := make(map[string]float64)
			for i, sample := range samples {
				if sample.at <= stimulus.at-period || sample.at > stimulus.at {
					continue
				}
				event := map[string]string{
					"$.detail.taskArn": "arn:aws:ecs:us-west-2:000000000000:task/fixture/" + sample.task,
					"$.id":             strconv.Itoa(i),
				}
				group, ok := event[taskField]
				require.True(t, ok, "crash metric reads an unavailable event field %q", taskField)
				tasks[group] = aggregate(queryParts[1], tasks[group], increment)
			}
			require.NotEmpty(t, tasks)
			var count float64
			for _, value := range tasks {
				count = aggregate(totalParts[1], count, value)
			}
			require.Equal(t, stimulus.want, count)
			require.Equal(t, stimulus.page, intakeAlarmFires(t, alarm, []float64{count}))
		})
	}
}
