package aws_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"regexp"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/poolguard"
)

// Each alarm counts its own log record once. The inputs use the messages, levels and field
// shapes of the real emitters, rendered through the slog handlers used by Dispatch builds.
// A change that counts the wrong level, matches a phrase in an attribute, or counts only one
// log format must fail here.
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
			metric: "IndexBuildFailed", level: slog.LevelError,
			message: "dispatch: an index build failed",
			args:    []any{"index", "public.example_k", "table", "public.example", "sqlstate", "23505", "error", "duplicate key"},
		},
		{
			metric: "IndexBuildOverdue", level: slog.LevelError,
			message: "dispatch: an index build is overdue",
			args:    []any{"index", "public.example_k", "table", "public.example", "owed_since", time.Unix(0, 0).UTC(), "building", false},
		},
		{
			metric: "OutboxInboxRefused", level: slog.LevelError,
			message: "dispatch outbox: the server refused the outbox's inbox",
			args:    []any{"inbox", "_INBOX_envoy.dispatch.example.>", "reason", "Permissions Violation for Subscription"},
		},
		{
			metric: "SearchCoverageReported", level: slog.LevelInfo,
			message: "dispatch embedqueue: search coverage reported",
			args:    []any{"items", int64(2), "current", int64(1), "lacking", int64(1), "failed", int64(0), "window_seconds", int64(43200)},
		},
		{
			metric: "NestedPoolAcquire", level: slog.LevelError,
			message: "dispatch: second pooled connection requested while one is held",
			args:    []any{"error", poolguard.ErrNestedAcquire, "stack", string(debug.Stack())},
		},
	} {
		for _, form := range forms {
			wrongLevel := slog.LevelWarn
			if row.level == slog.LevelError {
				wrongLevel = slog.LevelInfo
			}
			for _, sample := range []struct {
				name, message string
				level         slog.Level
				attrs         []any
				want          int
			}{
				{"wrong level", row.message, wrongLevel, row.args, 0},
				{"longer message", row.message + " again", row.level, row.args, 0},
				{"phrase in an attribute", "dispatch: a diagnostic", row.level, []any{"error", row.message}, 0},
				{"emitted record", row.message, row.level, row.args, 1},
			} {
				t.Run(row.metric+"/"+form.name+"/"+sample.name, func(t *testing.T) {
					var out bytes.Buffer
					slog.New(form.handler(&out)).Log(t.Context(), sample.level, sample.message, sample.attrs...)
					event := strings.TrimSuffix(out.String(), "\n")
					for metric, filters := range patterns {
						counted := 0
						for _, pattern := range filters {
							if strings.HasPrefix(pattern, `"`) {
								continue
							}
							if filterMatches(t, pattern, event) {
								counted++
							}
						}
						want := 0
						if metric == row.metric {
							want = sample.want
						}
						require.Equal(t, want, counted, "filters %q for %s against %s", filters, metric, event)
					}
					if sample.want > 0 {
						require.NotEmpty(t, patterns[row.metric], "no filter registered for %s", row.metric)
					}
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
	case strings.HasPrefix(pattern, "%") && strings.HasSuffix(pattern, "%"):
		return regexp.MustCompile(pattern[1 : len(pattern)-1]).MatchString(event)
	case strings.HasPrefix(pattern, "["):
		return spaceDelimitedMatches(t, pattern, event)
	}
	t.Fatalf("neither a JSON, space-delimited nor regex pattern: %s", pattern)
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
