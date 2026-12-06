package record

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// A log line that names a task carries the task's id as a string, and "" for the zero TaskID, as
// the daemon's reads log the task they read ("task", read.task). The fault it catches is a TaskID
// logged as its struct, whose one field is unexported, which slog's JSON handler writes as {} for
// every task and for none.
func TestATaskIsLoggedAsItsID(t *testing.T) {
	t.Parallel()
	a, _ := TaskOf("a")
	for _, tc := range []struct {
		name string
		task TaskID
		want string
	}{
		{"task a", a, "a"},
		{"the zero task", TaskID{}, ""},
	} {
		var line bytes.Buffer
		slog.New(slog.NewJSONHandler(&line, nil)).Info("read the pull request of a task", "task", tc.task)
		var logged map[string]any
		if err := json.Unmarshal(line.Bytes(), &logged); err != nil {
			t.Fatalf("decode the line that logs %s, %q: %v", tc.name, line.String(), err)
		}
		if got, ok := logged["task"].(string); !ok || got != tc.want {
			t.Fatalf("the line that logs %s is %s, want its task as the string %q", tc.name, strings.TrimSpace(line.String()), tc.want)
		}
	}
}
