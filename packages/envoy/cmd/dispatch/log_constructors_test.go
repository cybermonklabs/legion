package main

import (
	"log"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// TestTheLogConstructorsWriteTheCloudForm: the function main installs the default logger with,
// given a writer, makes the lines of slog and of the standard log package each one JSON object
// on it in the form Cloud Logging reads, and so does the CI reconcile's logger, which is built over
// the default's handler: each line has time (RFC 3339, UTC), severity, message and each of its
// attributes once, and neither msg nor level.
func TestTheLogConstructorsWriteTheCloudForm(t *testing.T) {
	// Not parallel: it sets the default logger and the log package's output (setDefaultLogger).
	logtest.Keep(t)
	var logged logtest.Buffer
	setDefaultLogger(&logged)

	slog.Info("dispatch: a line of the default logger", "key", "value")
	log.Printf("dispatch: a line of the log package")
	ciReconcileLogger().Warn("dispatch: a line of the CI reconcile's writer", slog.String("key", "value"))

	rows := []struct {
		severity, message string
		attrs             map[string]string
	}{
		{"INFO", "dispatch: a line of the default logger", map[string]string{"key": "value"}},
		{"INFO", "dispatch: a line of the log package", nil},
		{"WARNING", "dispatch: a line of the CI reconcile's writer", map[string]string{"key": "value", "machine_id": "ci-reconcile"}},
	}
	lines := logtest.CloudLines(t, logged.String())
	if len(lines) != len(rows) {
		t.Fatalf("want %d lines, one for each write, got %d:\n%s", len(rows), len(lines), logged.String())
	}
	for i, row := range rows {
		entry := lines[i]
		if got := logtest.MemberText(entry["severity"]); got != row.severity {
			t.Errorf("line %d: severity = %q, want %q: %v", i, got, row.severity, entry)
		}
		if got := logtest.MemberText(entry["message"]); got != row.message {
			t.Errorf("line %d: message = %q, want %q: %v", i, got, row.message, entry)
		}
		for key, want := range row.attrs {
			if value := entry[key]; value.Kind() != '"' || logtest.MemberText(value) != want {
				t.Errorf("line %d: %s = %s, want the string %q: %v", i, key, value, want, entry)
			}
		}
	}
}
