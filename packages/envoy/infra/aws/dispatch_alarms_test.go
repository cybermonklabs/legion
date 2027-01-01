package aws_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/poolguard"
)

// Each alarm on a line of Dispatch's server counts that line once in either form, so neither alarm
// goes quiet while a build of the other form writes to the log group: the slog text the server
// writes, and the JSON object of a build whose server installs logging.NewCloudHandler. Each line
// is the writer's record, its message and attributes as its source passes them, rendered through
// the handler a build installs as the default: slog.NewTextHandler or logging.NewCloudHandler. The
// controls are the same records at INFO, which no filter counts.
func TestDispatchLogAlarmsCountTheirLineInEitherForm(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	patterns := map[string][]string{}
	for _, c := range children {
		if c.Type == metricFilterType {
			metric := c.Inputs["metricTransformation"].ObjectValue()["name"].StringValue()
			patterns[metric] = append(patterns[metric], c.Inputs["pattern"].StringValue())
		}
	}
	forms := []struct {
		name    string
		handler func(*bytes.Buffer) slog.Handler
	}{
		{"text", func(w *bytes.Buffer) slog.Handler { return slog.NewTextHandler(w, nil) }},
		{"json", func(w *bytes.Buffer) slog.Handler { return logging.NewCloudHandler(w) }},
	}
	for _, row := range []struct {
		metric  string
		level   slog.Level
		message string
		args    []any
	}{
		{
			metric: "StreamSubjectsDropped", level: slog.LevelWarn,
			message: "envoy nats stream subject replaced by an overlapping one",
			args:    []any{slog.String("dropped", "notifications.legion.>"), slog.Any("kept", []string{"notifications.legion.*", "notifications.legion.*.*"})},
		},
		{
			metric: "NestedPoolAcquire", level: slog.LevelError,
			message: "dispatch: second pooled connection requested while one is held",
			args:    []any{"error", poolguard.ErrNestedAcquire, "stack", string(debug.Stack())},
		},
		{
			metric: "MergeBotStandstill", level: slog.LevelWarn,
			message: "dispatch: merge bot: landing stands still",
			args:    []any{"repo", "acme/widgets", "reason", "the delivery rank of #2 is not read"},
		},
		{
			metric: "MergeBotUntestedTree", level: slog.LevelError,
			message: "dispatch: merge bot: a merge gave an untested tree",
			args:    []any{"repo", "acme/widgets", "number", 2, "tree", "merged", "tested", "staged"},
		},
	} {
		for _, form := range forms {
			for _, level := range []slog.Level{row.level, slog.LevelInfo} {
				t.Run(row.metric+" "+form.name+" "+level.String(), func(t *testing.T) {
					var out bytes.Buffer
					slog.New(form.handler(&out)).Log(t.Context(), level, row.message, row.args...)
					event := strings.TrimSuffix(out.String(), "\n")
					counted := 0
					for _, pattern := range patterns[row.metric] {
						if filterMatches(t, pattern, event) {
							counted++
						}
					}
					want := 0
					if level == row.level {
						want = 1
					}
					require.Equal(t, want, counted, "the filters of %s, %q, against %s", row.metric, patterns[row.metric], event)
				})
			}
		}
	}
}

// CloudWatch Logs refuses a space-delimited or JSON filter pattern that holds more than two regular
// expressions ("There is a limit of 2 regex for each filter pattern when creating a delimited or JSON
// filter pattern for metric filters and subscription filters", Filter pattern syntax, Supported
// regular expressions (regex) syntax), so the update that creates such a filter fails. A regular
// expression stands between two percent signs, which no expression can hold.
func TestDispatchLogFiltersHoldAtMostTwoRegularExpressions(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	read := map[string]bool{}
	for name, c := range children {
		if c.Type != metricFilterType {
			continue
		}
		pattern := c.Inputs["pattern"].StringValue()
		read[name] = true
		signs := strings.Count(pattern, "%")
		if signs%2 != 0 {
			t.Errorf("%s holds an unpaired percent sign: %s", name, pattern)
		} else if signs/2 > 2 {
			t.Errorf("%s holds %d regular expressions, past CloudWatch's 2: %s", name, signs/2, pattern)
		}
	}
	for _, name := range []string{"dispatch-merge-bot-standstill-filter", "dispatch-merge-bot-untested-tree-filter", "dispatch-nested-pool-acquire-filter"} {
		require.True(t, read[name], "aws:Dispatch registers no %s: the filters read are %v", name, read)
	}
}

// The merge bot's standstill and untested-tree alarms page for each repository on its own: plan
// t-landing-wait (6) has the standstill of one member page "through the same per-repository alert".
// Each filter of their lines counts the line under the dimension Repository, which it reads from the
// line's repo in either form, and each alarm is a Metrics Insights query grouped by that dimension, so
// each repository is a contributor of the alarm and pages alone. A query of such an alarm, one of
// several time series, needs an ORDER BY clause beside its GROUP BY ("When creating multi-time series
// alarms, you must include two key clauses in your query", CloudWatch's Alarm data queries, Metrics
// Insights). A transformation with dimensions takes no default value (CloudWatch Logs refuses both).
func TestMergeBotAlarmsPageForEachRepository(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	const namespace = "Dispatch/dispatch"
	lines := map[string]struct {
		level   slog.Level
		message string
		args    []any
	}{
		"MergeBotStandstill":   {slog.LevelWarn, "dispatch: merge bot: landing stands still", []any{"repo", "acme/widgets", "reason", "no staging starts"}},
		"MergeBotUntestedTree": {slog.LevelError, "dispatch: merge bot: a merge gave an untested tree", []any{"repo", "acme/widgets", "number", 2, "tree", "merged", "tested", "staged"}},
	}
	for metric, line := range lines {
		filters := 0
		for name, c := range children {
			if c.Type != metricFilterType {
				continue
			}
			transformation := c.Inputs["metricTransformation"].ObjectValue()
			if transformation["name"].StringValue() != metric {
				continue
			}
			filters++
			pattern := c.Inputs["pattern"].StringValue()
			dimensions := transformation["dimensions"]
			require.True(t, dimensions.IsObject(), "%s counts %s under no dimension", name, metric)
			token := dimensions.ObjectValue()["Repository"].StringValue()
			require.True(t, !transformation["defaultValue"].HasValue() || transformation["defaultValue"].IsNull(), "%s has dimensions and a default value", name)
			var out bytes.Buffer
			handler := slog.Handler(slog.NewTextHandler(&out, nil))
			want := "repo=acme/widgets"
			if strings.HasPrefix(pattern, "{") {
				handler, want = logging.NewCloudHandler(&out), "acme/widgets"
			}
			slog.New(handler).Log(t.Context(), line.level, line.message, line.args...)
			event := strings.TrimSuffix(out.String(), "\n")
			require.True(t, filterMatches(t, pattern, event), "%s does not count %s", name, event)
			require.Equal(t, want, dimensionValue(t, pattern, token, event), "the Repository of %s from %s", name, event)
		}
		require.Equal(t, 2, filters, "the filters of %s", metric)
	}
	for alarm, metric := range map[string]string{"merge-bot-standstill": "MergeBotStandstill", "merge-bot-untested-tree": "MergeBotUntestedTree"} {
		a, ok := children["dispatch-"+alarm]
		require.True(t, ok, "aws:Dispatch registers %s", alarm)
		queries := a.Inputs["metricQueries"]
		require.True(t, queries.IsArray() && len(queries.ArrayValue()) == 1, "%s reads no Metrics Insights query: %v", alarm, a.Inputs)
		query := queries.ArrayValue()[0].ObjectValue()
		require.Equal(t, fmt.Sprintf(`SELECT SUM(%s) FROM SCHEMA("%s", Repository) GROUP BY Repository ORDER BY SUM() DESC`, metric, namespace), query["expression"].StringValue(), "the query of %s", alarm)
		require.True(t, query["returnData"].BoolValue(), "%s returns no data from its query", alarm)
		require.Equal(t, 300.0, query["period"].NumberValue())
	}
}

// dimensionValue is the value that CloudWatch Logs gives a dimension whose token is token, for event,
// a line that pattern counts: a JSON selector's value, or the named field of a space-delimited pattern.
func dimensionValue(t *testing.T, pattern, token, event string) string {
	t.Helper()
	if selector, ok := strings.CutPrefix(token, "$."); ok {
		var fields map[string]any
		require.NoError(t, json.Unmarshal([]byte(event), &fields))
		value, _ := fields[selector].(string)
		return value
	}
	name, ok := strings.CutPrefix(token, "$")
	require.True(t, ok, "token %q names no field", token)
	fields := delimitedFields(event)
	for i, term := range strings.Split(pattern[1:len(pattern)-1], ",") {
		if field, _, _ := strings.Cut(strings.TrimSpace(term), "="); field == name && i < len(fields) {
			return fields[i]
		}
	}
	t.Fatalf("%s names no field %s", pattern, name)
	return ""
}

func filterMatches(t *testing.T, pattern, event string) bool {
	t.Helper()
	switch {
	case strings.HasPrefix(pattern, "{"):
		var fields map[string]any
		if json.Unmarshal([]byte(event), &fields) != nil {
			return false
		}
		record := map[string]string{}
		for key, value := range fields {
			if s, ok := value.(string); ok {
				record[key] = s
			}
		}
		return jsonFilterMatches(t, pattern, record)
	case strings.HasPrefix(pattern, "["):
		return spaceDelimitedMatches(t, pattern, event)
	}
	t.Fatalf("neither a JSON nor a space-delimited pattern: %s", pattern)
	return false
}

func spaceDelimitedMatches(t *testing.T, pattern, event string) bool {
	t.Helper()
	require.True(t, strings.HasPrefix(pattern, "[") && strings.HasSuffix(pattern, "]"), "space-delimited brackets: %s", pattern)
	terms := strings.Split(pattern[1:len(pattern)-1], ",")
	fields := delimitedFields(event)
	for i, term := range terms {
		term = strings.TrimSpace(term)
		if term == "..." {
			require.Equal(t, len(terms)-1, i, "`...` ends %s", pattern)
			return true
		}
		if i == len(fields) {
			return false
		}
		_, value, ok := strings.Cut(term, "=")
		switch {
		case !ok:
		case len(value) > 1 && strings.HasPrefix(value, "%") && strings.HasSuffix(value, "%"):
			if !regexp.MustCompile(value[1 : len(value)-1]).MatchString(fields[i]) {
				return false
			}
		case !cloudWatchWildcardMatch(value, fields[i]):
			return false
		}
	}
	return len(fields) == len(terms)
}

func delimitedFields(event string) []string {
	var fields []string
	for rest := strings.TrimLeft(event, " "); rest != ""; rest = strings.TrimLeft(rest, " ") {
		if closer := map[byte]byte{'"': '"', '[': ']'}[rest[0]]; closer != 0 {
			if end := strings.IndexByte(rest[1:], closer); end >= 0 {
				fields = append(fields, rest[1:1+end])
				rest = rest[2+end:]
				continue
			}
		}
		end := strings.IndexByte(rest, ' ')
		if end < 0 {
			end = len(rest)
		}
		fields = append(fields, rest[:end])
		rest = rest[end:]
	}
	return fields
}
