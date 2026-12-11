package aws_test

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// cloudWatchMatches reports whether CloudWatch Logs' filter pattern counts line, for the two
// kinds of pattern aws:Dispatch registers: a quoted term, which matches a line holding it, and a
// space-delimited pattern, `[a, b=x, c=%re%, d=x*, ...]`, whose fields name the line's
// whitespace-separated words in order. A field with no `=` matches any word, `=x` the word x,
// `=x*` a word starting with x, `=%re%` a word re matches, and a last `...` any further words;
// without it the line has exactly as many words as the pattern has fields. The terms of
// TestDispatchLogFiltersCountTheLinesDispatchWrites were checked against CloudWatch's own
// TestMetricFilter, which counted the same lines.
func cloudWatchMatches(t *testing.T, pattern, line string) bool {
	t.Helper()
	if strings.HasPrefix(pattern, `"`) {
		term, ok := strings.CutSuffix(strings.TrimPrefix(pattern, `"`), `"`)
		require.True(t, ok, "a quoted term %q ends with its quote", pattern)
		return strings.Contains(line, term)
	}
	body, ok := strings.CutPrefix(pattern, "[")
	require.True(t, ok, "pattern %q is a quoted term or a space-delimited pattern", pattern)
	body, ok = strings.CutSuffix(body, "]")
	require.True(t, ok, "space-delimited pattern %q ends with ]", pattern)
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

// dispatchFilter is the pattern of the filter aws:Dispatch's rendering names name.
func dispatchFilter(t *testing.T, name string) string {
	t.Helper()
	for _, f := range rendering.DispatchMetricFilters("dispatch", "example/Dispatch", true) {
		if f.LogicalName == "dispatch-"+name {
			return f.Pattern
		}
	}
	t.Fatalf("aws:Dispatch registers no %s", name)
	return ""
}

// dispatchLines are the lines Dispatch's server writes through the handler its main installs
// (cmd/dispatch's prepareStartup: slog.NewTextHandler on stderr) while run runs, one per line.
func dispatchLines(t *testing.T, run func(*slog.Logger)) []string {
	t.Helper()
	var logs logtest.Buffer
	handler := slog.NewTextHandler(&logs, nil)
	logtest.SetDefault(t, handler)
	run(slog.New(handler))
	return strings.Split(strings.TrimRight(logs.String(), "\n"), "\n")
}

// Each filter aws:Dispatch registers counts the line Dispatch's own code writes for its event,
// and no other line it writes then. The stream-subject line is the bus's, at a start of
// Dispatch's publisher that finds a deployed ENVOY_NOTIFICATIONS subject overlapping one of its
// own; the nested-acquire line is the pool guard's, at a transaction asked for while one is held.
// The control rows are the same words logged at another level, or quoted in another message,
// which the filters must not count.
func TestDispatchLogFiltersCountTheLinesDispatchWrites(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault), which the pool
	// guard logs to.
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream()
	require.NoError(t, err)
	const foreign = "notifications.legion.example.>"
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{foreign}, Storage: nats.FileStorage})
	require.NoError(t, err)

	streamLines := dispatchLines(t, func(logger *slog.Logger) {
		client, err := bus.ConnectOwningStream([]string{url}, bus.WithName("dispatch"), bus.WithLogger(logger))
		require.NoError(t, err)
		client.Close()
	})
	poolLines := dispatchLines(t, func(*slog.Logger) {
		ctx, release := store.HoldsConnection(context.Background())
		defer release()
		_, err := store.NewPool(nil).Begin(ctx)
		require.ErrorIs(t, err, store.ErrNestedAcquire)
	})

	for _, row := range []struct {
		filter, message string
		lines           []string
	}{
		{"stream-subject-dropped-filter", "envoy nats stream subject replaced by an overlapping one", streamLines},
		{"nested-pool-acquire-filter", "dispatch: second pooled connection requested while one is held", poolLines},
	} {
		t.Run(row.filter, func(t *testing.T) {
			pattern := dispatchFilter(t, row.filter)
			var counted, written []string
			for _, line := range row.lines {
				if strings.Contains(line, `msg="`+row.message+`"`) {
					written = append(written, line)
				}
				if cloudWatchMatches(t, pattern, line) {
					counted = append(counted, line)
				}
			}
			require.Len(t, written, 1, "Dispatch writes one %q line:\n%s", row.message, strings.Join(row.lines, "\n"))
			require.Equal(t, written, counted, "the filter counts exactly that line")

			line := written[0]
			for _, control := range []string{
				strings.Replace(line, " level=WARN ", " level=INFO ", 1),
				strings.Replace(line, " level=ERROR ", " level=INFO ", 1),
				strings.Replace(line, `msg="`+row.message+`"`, `msg="quoting `+row.message+`"`, 1),
			} {
				if control != line {
					require.False(t, cloudWatchMatches(t, pattern, control), "control %q", control)
				}
			}
		})
	}
}

// The patterns this test's matcher reads are the shapes it reads, so a filter rewritten into
// another shape fails here rather than passing a matcher that misreads it.
func TestDispatchLogFiltersAreShapesTheMatcherReads(t *testing.T) {
	for _, f := range rendering.DispatchMetricFilters("dispatch", "example/Dispatch", true) {
		shaped := strings.HasPrefix(f.Pattern, `"`) && strings.Count(f.Pattern, `"`) == 2 ||
			strings.HasPrefix(f.Pattern, "[") && strings.HasSuffix(f.Pattern, "]") && !strings.ContainsAny(f.Pattern, "&|{}")
		require.True(t, shaped, "%s: %s", f.LogicalName, f.Pattern)
	}
	require.True(t, cloudWatchMatches(t, `"`+rendering.BrokerCallerWrittenLine+`"`, rendering.BrokerCallerWrittenLine))
}

// The filters aws:Dispatch registers are rendering.DispatchMetricFilters, the ones `envoy-infra
// render metric-filters --component dispatch` prints: with the broker input, and without it.
func TestDispatchRegistersTheRenderedFilters(t *testing.T) {
	for _, row := range []struct {
		name   string
		args   func() *envoyaws.DispatchArgs
		broker bool
	}{{"no broker", minimalDispatchArgs, false}, {"a broker", listenerDispatchArgs, true}} {
		t.Run(row.name, func(t *testing.T) {
			children, err := runDefaultDispatch(t, row.args())
			require.NoError(t, err)
			var registered []rendering.MetricFilter
			for name, r := range children {
				if r.Type != "aws:cloudwatch/logMetricFilter:LogMetricFilter" {
					continue
				}
				transformation := r.Inputs["metricTransformation"].ObjectValue()
				registered = append(registered, rendering.MetricFilter{
					LogicalName: name, Pattern: r.Inputs["pattern"].StringValue(),
					MetricName: transformation["name"].StringValue(), MetricNamespace: transformation["namespace"].StringValue(),
				})
			}
			require.ElementsMatch(t, rendering.DispatchMetricFilters("dispatch", "Dispatch/dispatch", row.broker), registered)
		})
	}
}
