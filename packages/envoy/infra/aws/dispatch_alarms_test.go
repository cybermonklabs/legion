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
// goes quiet while builds of the other form write to the log group: the JSON object
// logging.NewCloudHandler writes, and the slog text earlier builds wrote, which the log group keeps
// from their tasks and a rollback writes again. Each line is the writer's record, its message and
// attributes as its source passes them, rendered through the handler each build installs as the
// default: slog.NewTextHandler, the text build's, and logging.NewCloudHandler. The controls are the
// same records at INFO, which no filter counts.
func TestDispatchLogAlarmsCountTheirLineInEitherForm(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	patterns := map[string][]string{} // each metric's filters' patterns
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
			// internal/bus/stream.go, streamReconciliation.log, with the subjects of
			// TestEnsureStreamWithConfigNamesEverySubjectThatReplacedAnOverlappingOne.
			metric: "StreamSubjectsDropped", level: slog.LevelWarn,
			message: "envoy nats stream subject replaced by an overlapping one",
			args:    []any{slog.String("dropped", "notifications.legion.>"), slog.Any("kept", []string{"notifications.legion.*", "notifications.legion.*.*"})},
		},
		{
			// internal/dispatch/store/pool.go, logRefusal, and poolguard's logReadRefusal.
			metric: "NestedPoolAcquire", level: slog.LevelError,
			message: "dispatch: second pooled connection requested while one is held",
			args:    []any{"error", poolguard.ErrNestedAcquire, "stack", string(debug.Stack())},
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

// filterMatches evaluates a CloudWatch Logs filter pattern, JSON or space-delimited, against one
// log event.
func filterMatches(t *testing.T, pattern, event string) bool {
	t.Helper()
	switch {
	case strings.HasPrefix(pattern, "{"):
		var fields map[string]any
		if json.Unmarshal([]byte(event), &fields) != nil {
			return false // a JSON filter matches only an event that is a JSON object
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

// spaceDelimitedMatches evaluates a CloudWatch Logs space-delimited filter pattern made of the
// terms Dispatch's text filters use, `name`, `name=literal` with `*` wildcards, `name=%regex%` and
// a last `...`, against event, split into fields as CloudWatch splits one (delimitedFields).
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
		case !ok: // a bare name takes any field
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

// delimitedFields splits event at each space, where a field that starts with `"` or `[` runs to
// its closing `"` or `]`, which it drops, and the text after the closer starts the next field.
// Elsewhere a quote or a bracket is a character of its field, as CloudWatch reads a text line's
// `msg="envoy nats`: `msg="envoy`, then `nats`.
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
