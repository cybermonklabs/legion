package aws_test

import (
	"bytes"
	"encoding/json"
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
