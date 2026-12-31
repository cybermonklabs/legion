package aws_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/infra/render"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/poolguard"
)

func cloudWatchMatches(t *testing.T, pattern, line string) bool {
	t.Helper()
	if strings.HasPrefix(pattern, `"`) {
		term, ok := strings.CutSuffix(strings.TrimPrefix(pattern, `"`), `"`)
		require.True(t, ok && term != "" && !strings.Contains(term, `"`), "a single quoted term: %q", pattern)
		return strings.Contains(line, term)
	}
	return filterMatches(t, pattern, line)
}

func dispatchFilter(t *testing.T, children map[string]pulumitest.Registration, name string) string {
	t.Helper()
	r, ok := children["dispatch-"+name]
	require.True(t, ok, "aws:Dispatch registers %s", name)
	require.Equal(t, metricFilterType, r.Type)
	return r.Inputs["pattern"].StringValue()
}

//nolint:paralleltest // The pool guard logs through the process-wide default logger.
func TestDispatchLogFiltersCountTheLinesDispatchWrites(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)

	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	ctx, release := poolguard.HoldsConnection(t.Context())
	defer release()
	_, err = store.NewPool(nil).Begin(ctx)
	require.ErrorIs(t, err, poolguard.ErrNestedAcquire)

	const poolMessage = "dispatch: second pooled connection requested while one is held"
	poolLines := strings.Split(strings.TrimRight(logs.String(), "\n"), "\n")
	var written, counted []string
	poolPattern := dispatchFilter(t, children, "nested-pool-acquire-filter")
	for _, line := range poolLines {
		if strings.Contains(line, `msg="`+poolMessage+`"`) {
			written = append(written, line)
		}
		if cloudWatchMatches(t, poolPattern, line) {
			counted = append(counted, line)
		}
	}
	require.Len(t, written, 1, "Dispatch writes one %q line:\n%s", poolMessage, logs.String())
	require.Equal(t, written, counted, "the filter counts just that line")
	requireDispatchFilterControls(t, poolPattern, written[0], "ERROR", poolMessage)

	var cloud logtest.Buffer
	logtest.SetDefault(t, logging.NewCloudHandler(&cloud))
	_, err = store.NewPool(nil).Begin(ctx)
	require.ErrorIs(t, err, poolguard.ErrNestedAcquire)
	poolJSONPattern := dispatchFilter(t, children, "nested-pool-acquire-json-filter")
	var cloudWritten, cloudCounted []string
	for _, line := range strings.Split(strings.TrimRight(cloud.String(), "\n"), "\n") {
		if strings.Contains(line, `"message":"`+poolMessage+`"`) {
			cloudWritten = append(cloudWritten, line)
		}
		if filterMatches(t, poolJSONPattern, line) {
			cloudCounted = append(cloudCounted, line)
		}
		require.False(t, cloudWatchMatches(t, poolPattern, line), "the text filter counts no JSON line: %s", line)
	}
	require.Len(t, cloudWritten, 1, "Dispatch's Cloud form writes one %q line:\n%s", poolMessage, cloud.String())
	require.Equal(t, cloudWritten, cloudCounted, "the JSON filter counts just that line")
	requireDispatchJSONFilterControls(t, poolJSONPattern, cloudWritten[0], "ERROR", poolMessage)
	for _, line := range written {
		require.False(t, filterMatches(t, poolJSONPattern, line), "the JSON filter counts no text line: %s", line)
	}

	for _, name := range []string{"dispatch-stream-subject-dropped", "dispatch-stream-subject-dropped-filter", "dispatch-stream-subject-dropped-json-filter"} {
		assertNotRegistered(t, children, name)
	}
}

func requireDispatchJSONFilterControls(t *testing.T, pattern, line, severity, message string) {
	t.Helper()
	for _, control := range []string{
		strings.Replace(line, `"severity":"`+severity+`"`, `"severity":"INFO"`, 1),
		strings.Replace(line, `"message":"`+message+`"`, `"message":"quoting `+message+`"`, 1),
	} {
		require.NotEqual(t, line, control, "the control must change the emitted line")
		require.False(t, filterMatches(t, pattern, control), "control %q", control)
	}
}

func requireDispatchFilterControls(t *testing.T, pattern, line, level, message string) {
	t.Helper()
	for _, control := range []string{
		strings.Replace(line, " level="+level+" ", " level=INFO ", 1),
		strings.Replace(line, `msg="`+message+`"`, `msg="quoting `+message+`"`, 1),
	} {
		require.NotEqual(t, line, control, "the control must change the emitted line")
		require.False(t, cloudWatchMatches(t, pattern, control), "control %q", control)
	}
}

// The command prints the registered filters, and each alarm reads its own filter's metric.
func TestDispatchRegistersTheRenderedFilters(t *testing.T) {
	t.Parallel()
	type expectation struct{ filter, alarm, metric string }
	for _, row := range []struct {
		name   string
		args   func() *envoyaws.DispatchArgs
		broker bool
	}{{"no broker", minimalDispatchArgs, false}, {"a broker", listenerDispatchArgs, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			children, err := runDefaultDispatch(t, row.args())
			require.NoError(t, err)
			const namespace = "Dispatch/dispatch"
			args := []string{"metric-filters", "--component", "dispatch", "--metric-namespace", namespace, "--logical-name-prefix", "dispatch", "--json"}
			if row.broker {
				args = append(args, "--broker")
			}
			var stdout, stderr bytes.Buffer
			require.Zero(t, render.Command(args, &stdout, &stderr), stderr.String())
			require.Empty(t, stderr.String())
			var rendered []rendering.MetricFilter
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &rendered))

			want := []expectation{
				{"index-build-failed-filter", "index-build-failed", "IndexBuildFailed"},
				{"index-build-failed-json-filter", "index-build-failed", "IndexBuildFailed"},
				{"index-build-overdue-filter", "index-build-overdue", "IndexBuildOverdue"},
				{"index-build-overdue-json-filter", "index-build-overdue", "IndexBuildOverdue"},
				{"outbox-inbox-refused-filter", "outbox-inbox-refused", "OutboxInboxRefused"},
				{"outbox-inbox-refused-json-filter", "outbox-inbox-refused", "OutboxInboxRefused"},
				{"search-coverage-reported-filter", "search-coverage-silent", "SearchCoverageReported"},
				{"search-coverage-reported-json-filter", "search-coverage-silent", "SearchCoverageReported"},
				{"nested-pool-acquire-filter", "nested-pool-acquire", "NestedPoolAcquire"},
				{"nested-pool-acquire-json-filter", "nested-pool-acquire", "NestedPoolAcquire"},
			}
			if row.broker {
				want = append(want, expectation{
					"broker-caller-token-written-filter", "broker-caller-token-stale", "BrokerCallerTokenWritten",
				})
			}
			require.Len(t, rendered, len(want))
			byName := make(map[string]rendering.MetricFilter, len(rendered))
			for _, filter := range rendered {
				byName[filter.LogicalName] = filter
			}
			for _, w := range want {
				f, ok := byName["dispatch-"+w.filter]
				require.True(t, ok, "renderer includes %s", w.filter)
				require.Equal(t, w.metric, f.MetricName)
				require.Equal(t, namespace, f.MetricNamespace)
				a, ok := children["dispatch-"+w.alarm]
				require.True(t, ok, "aws:Dispatch registers %s", w.alarm)
				require.Equal(t, metricAlarmType, a.Type)
				require.Equal(t, w.metric, a.Inputs["metricName"].StringValue())
				require.Equal(t, namespace, a.Inputs["namespace"].StringValue())
			}

			var registered []rendering.MetricFilter
			for name, r := range children {
				if r.Type != metricFilterType {
					continue
				}
				transformation := r.Inputs["metricTransformation"].ObjectValue()
				registered = append(registered, rendering.MetricFilter{
					LogicalName: name, Pattern: r.Inputs["pattern"].StringValue(),
					MetricName: transformation["name"].StringValue(), MetricNamespace: transformation["namespace"].StringValue(),
				})
			}
			require.ElementsMatch(t, registered, rendered)
		})
	}
}

func assertNotRegistered(t *testing.T, children map[string]pulumitest.Registration, name string) {
	t.Helper()
	_, found := children[name]
	if found {
		t.Errorf("unexpected resource %s", name)
	}
}

func TestDispatchSearchCoverageAlarmUsesTheWorkerHeartbeat(t *testing.T) {
	t.Parallel()
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)

	alarm := children["dispatch-search-coverage-silent"]
	require.Equal(t, metricAlarmType, alarm.Type)
	require.Equal(t, "SearchCoverageReported", alarm.Inputs["metricName"].StringValue())
	require.Equal(t, "Sum", alarm.Inputs["statistic"].StringValue())
	require.Equal(t, 1.0, alarm.Inputs["threshold"].NumberValue())
	require.Equal(t, "LessThanThreshold", alarm.Inputs["comparisonOperator"].StringValue())
	require.Equal(t, "breaching", alarm.Inputs["treatMissingData"].StringValue())
	require.Equal(t, 900.0, alarm.Inputs["period"].NumberValue())
	require.Equal(t, 4.0, alarm.Inputs["evaluationPeriods"].NumberValue())
	require.Equal(t, 4.0, alarm.Inputs["datapointsToAlarm"].NumberValue())

	backup := children["dispatch-backup-dump-absent"]
	require.Equal(t, metricAlarmType, backup.Type)
	require.Equal(t, "DumpBytes", backup.Inputs["metricName"].StringValue())
	require.Equal(t, "Dispatch/dispatch-backup", backup.Inputs["namespace"].StringValue())
	require.Equal(t, "breaching", backup.Inputs["treatMissingData"].StringValue())
}

func TestDispatchSplitRolesWatchErrorsFromBothGroupsAndCoverageFromWorkers(t *testing.T) {
	t.Parallel()
	args := minimalDispatchArgs()
	args.Roles = []envoyaws.DispatchRoleArgs{
		{Name: "web", Roles: []string{"api", "rooms"}, Replicas: new(1)},
		{Name: "jobs", Roles: []string{"worker"}, Replicas: new(2)},
	}
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)

	logGroups := map[string][]string{}
	for _, resource := range children {
		if resource.Type != metricFilterType {
			continue
		}
		metric := resource.Inputs["metricTransformation"].ObjectValue()
		name := metric["name"].StringValue()
		logGroups[name] = append(logGroups[name], resource.Inputs["logGroupName"].StringValue())
		require.Equal(t, "Dispatch/dispatch", metric["namespace"].StringValue())
		require.Equal(t, "1", metric["value"].StringValue())
		require.Equal(t, "0", metric["defaultValue"].StringValue())
	}
	bothGroups := []string{"/ecs/dispatch", "/ecs/dispatch", "/ecs/dispatch-worker", "/ecs/dispatch-worker"}
	for alarm, metric := range map[string]string{
		"nested-pool-acquire":  "NestedPoolAcquire",
		"index-build-failed":   "IndexBuildFailed",
		"index-build-overdue":  "IndexBuildOverdue",
		"outbox-inbox-refused": "OutboxInboxRefused",
	} {
		require.ElementsMatch(t, bothGroups, logGroups[metric], metric)
		r := children["dispatch-"+alarm]
		require.Equal(t, metricAlarmType, r.Type)
		require.Equal(t, metric, r.Inputs["metricName"].StringValue())
		require.Equal(t, "Dispatch/dispatch", r.Inputs["namespace"].StringValue())
		require.Equal(t, "Sum", r.Inputs["statistic"].StringValue())
		require.Equal(t, "GreaterThanOrEqualToThreshold", r.Inputs["comparisonOperator"].StringValue())
		require.Equal(t, "notBreaching", r.Inputs["treatMissingData"].StringValue())
		require.Equal(t, 1.0, r.Inputs["threshold"].NumberValue())
	}
	require.ElementsMatch(t, []string{"/ecs/dispatch-worker", "/ecs/dispatch-worker"}, logGroups["SearchCoverageReported"])
	var alarmNames []string
	for name, resource := range children {
		if resource.Type == metricAlarmType && resource.Inputs["metricName"].IsString() &&
			resource.Inputs["metricName"].StringValue() == "SearchCoverageReported" {
			alarmNames = append(alarmNames, name)
		}
	}
	require.Equal(t, []string{"dispatch-search-coverage-silent"}, alarmNames)
}

func TestDispatchAlarmUpgradeReusesTheRetiredRegexFilterSlot(t *testing.T) {
	t.Parallel()
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	replacement := children["dispatch-index-build-failed-filter"]
	require.Equal(t, metricFilterType, replacement.Type)
	require.True(t, replacement.RPC.GetDeleteBeforeReplace())
	require.Len(t, replacement.RPC.GetAliases(), 1)
	prior := replacement.RPC.GetAliases()[0].GetSpec()
	require.NotNil(t, prior)
	require.Equal(t, "dispatch-stream-subject-dropped-filter", prior.GetName())

	regexFilters := 0
	for _, resource := range children {
		if resource.Type == metricFilterType && resource.Inputs["logGroupName"].StringValue() == "/ecs/dispatch" &&
			strings.Contains(resource.Inputs["pattern"].StringValue(), "%") {
			regexFilters++
		}
	}
	require.Positive(t, regexFilters)
	require.LessOrEqual(t, regexFilters, 5, "CloudWatch regex-bearing filters allowed in one log group")
}
