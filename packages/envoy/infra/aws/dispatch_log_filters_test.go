package aws_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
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

// cloudWatchMatches reports whether CloudWatch Logs' filter pattern counts line, for the two
// kinds of pattern aws:Dispatch registers: a quoted term, which matches a line holding it, and a
// space-delimited pattern, `[a, b=x, c=%re%, d=x*, ...]`, whose fields name the line's
// whitespace-separated words in order. A field with no `=` matches any word, `=x` the word x,
// `=x*` a word starting with x, `=%re%` a word re matches, and a last `...` any further words;
// without it the line has exactly as many words as the pattern has fields.
func cloudWatchMatches(t *testing.T, pattern, line string) bool {
	t.Helper()
	if strings.HasPrefix(pattern, `"`) {
		term, ok := strings.CutSuffix(strings.TrimPrefix(pattern, `"`), `"`)
		require.True(t, ok && term != "" && !strings.Contains(term, `"`), "a single quoted term: %q", pattern)
		return strings.Contains(line, term)
	}
	body, ok := strings.CutPrefix(pattern, "[")
	require.True(t, ok, "pattern %q is a quoted term or a space-delimited pattern", pattern)
	body, ok = strings.CutSuffix(body, "]")
	require.True(t, ok, "space-delimited pattern %q ends with ]", pattern)
	require.False(t, strings.ContainsAny(body, "&|{}"), "the matcher only reads individual field tests")
	fields := strings.Split(body, ",")
	words := strings.Fields(line)
	rest := false
	if last := strings.TrimSpace(fields[len(fields)-1]); last == "..." {
		rest, fields = true, fields[:len(fields)-1]
	}
	if len(words) < len(fields) || (!rest && len(words) != len(fields)) {
		return false
	}
	for i, field := range fields {
		_, want, named := strings.Cut(strings.TrimSpace(field), "=")
		switch {
		case !named:
		case strings.HasPrefix(want, "%") && strings.HasSuffix(want, "%") && len(want) > 1:
			if !regexp.MustCompile(want[1 : len(want)-1]).MatchString(words[i]) {
				return false
			}
		case strings.HasSuffix(want, "*"):
			if !strings.HasPrefix(words[i], strings.TrimSuffix(want, "*")) {
				return false
			}
		case words[i] != want:
			return false
		}
	}
	return true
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

	// Dispatch no longer owns the stream. Its registered filter still recognizes lines from
	// older Dispatch binaries that reconciled the stream and wrote the warning.
	const legacyMessage = "envoy nats stream subject replaced by an overlapping one"
	legacyLine := `time=fixture level=WARN msg="` + legacyMessage + `" dropped=notifications.legion.example.> kept=[notifications.legion.>]`
	legacyPattern := dispatchFilter(t, children, "stream-subject-dropped-filter")
	require.True(t, cloudWatchMatches(t, legacyPattern, legacyLine))
	requireDispatchFilterControls(t, legacyPattern, legacyLine, "WARN", legacyMessage)
	legacyJSONLine := `{"time":"fixture","severity":"WARNING","message":"` + legacyMessage + `","dropped":"notifications.legion.example.>","kept":["notifications.legion.>"]}`
	legacyJSONPattern := dispatchFilter(t, children, "stream-subject-dropped-json-filter")
	require.True(t, filterMatches(t, legacyJSONPattern, legacyJSONLine))
	requireDispatchJSONFilterControls(t, legacyJSONPattern, legacyJSONLine, "WARNING", legacyMessage)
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
				{"stream-subject-dropped-filter", "stream-subject-dropped", "StreamSubjectsDropped"},
				{"stream-subject-dropped-json-filter", "stream-subject-dropped", "StreamSubjectsDropped"},
				{"nested-pool-acquire-filter", "nested-pool-acquire", "NestedPoolAcquire"},
				{"nested-pool-acquire-json-filter", "nested-pool-acquire", "NestedPoolAcquire"},
				{"merge-bot-standstill-filter", "merge-bot-standstill", "MergeBotStandstill"},
				{"merge-bot-standstill-json-filter", "merge-bot-standstill", "MergeBotStandstill"},
				{"merge-bot-untested-tree-filter", "merge-bot-untested-tree", "MergeBotUntestedTree"},
				{"merge-bot-untested-tree-json-filter", "merge-bot-untested-tree", "MergeBotUntestedTree"},
			}
			if row.broker {
				want = append(want, expectation{
					"broker-caller-token-written-filter", "broker-caller-token-stale", "BrokerCallerTokenWritten",
				})
			}
			require.Len(t, rendered, len(want))
			for i, w := range want {
				require.Equal(t, "dispatch-"+w.filter, rendered[i].LogicalName)
				require.Equal(t, w.metric, rendered[i].MetricName)
				require.Equal(t, namespace, rendered[i].MetricNamespace)
				a, ok := children["dispatch-"+w.alarm]
				require.True(t, ok, "aws:Dispatch registers %s", w.alarm)
				require.Equal(t, metricAlarmType, a.Type)
				if len(rendered[i].Dimensions) > 0 {
					// TestMergeBotAlarmsPageForEachRepository reads the query of an alarm grouped by a dimension.
					require.Contains(t, a.Inputs["metricQueries"].ArrayValue()[0].ObjectValue()["expression"].StringValue(), fmt.Sprintf(`SUM(%s) FROM SCHEMA("%s",`, w.metric, namespace))
					continue
				}
				require.Equal(t, w.metric, a.Inputs["metricName"].StringValue())
				require.Equal(t, namespace, a.Inputs["namespace"].StringValue())
			}

			var registered []rendering.MetricFilter
			for name, r := range children {
				if r.Type != metricFilterType {
					continue
				}
				transformation := r.Inputs["metricTransformation"].ObjectValue()
				var dimensions map[string]string
				if d := transformation["dimensions"]; d.IsObject() {
					dimensions = map[string]string{}
					for key, value := range d.ObjectValue() {
						dimensions[string(key)] = value.StringValue()
					}
				}
				registered = append(registered, rendering.MetricFilter{
					LogicalName: name, Pattern: r.Inputs["pattern"].StringValue(),
					MetricName: transformation["name"].StringValue(), MetricNamespace: transformation["namespace"].StringValue(),
					Dimensions: dimensions,
				})
			}
			require.ElementsMatch(t, registered, rendered)
		})
	}
}
