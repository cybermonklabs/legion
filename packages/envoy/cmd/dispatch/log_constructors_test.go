package main

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"log"
	"log/slog"
	"strings"
	"testing"
	"time"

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
	lines := strings.Split(strings.TrimSuffix(logged.String(), "\n"), "\n")
	if len(lines) != len(rows) {
		t.Fatalf("want %d lines, one for each write, got %d:\n%s", len(rows), len(lines), logged.String())
	}
	for i, row := range rows {
		line := lines[i]
		var entry map[string]jsontext.Value
		if err := jsonv2.Unmarshal([]byte(line), &entry); err != nil {
			t.Errorf("line %d is not one JSON object that names each member once: %v\n%s", i, err, line)
			continue
		}
		member := func(key string) string {
			var value string
			if raw, ok := entry[key]; !ok || jsonv2.Unmarshal(raw, &value) != nil {
				t.Errorf("line %d has no string %s: %s", i, key, line)
			}
			return value
		}
		if stamp, err := time.Parse(time.RFC3339Nano, member("time")); err != nil || stamp.Location() != time.UTC {
			t.Errorf("line %d: time is not RFC 3339 in UTC (%v): %s", i, err, line)
		}
		if got := member("severity"); got != row.severity {
			t.Errorf("line %d: severity = %q, want %q: %s", i, got, row.severity, line)
		}
		if got := member("message"); got != row.message {
			t.Errorf("line %d: message = %q, want %q: %s", i, got, row.message, line)
		}
		for key, want := range row.attrs {
			if got := member(key); got != want {
				t.Errorf("line %d: %s = %q, want %q: %s", i, key, got, want, line)
			}
		}
		for _, key := range []string{slog.MessageKey, slog.LevelKey} {
			if _, ok := entry[key]; ok {
				t.Errorf("line %d carries %s beside severity and message: %s", i, key, line)
			}
		}
	}
}
