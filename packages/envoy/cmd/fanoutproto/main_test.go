package main

import (
	"bytes"
	"log/slog"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

// Each window line begins where the one before it ended, so the lines tile the run: its
// window_start is the time of the line before it, the first's the time the windows began, and no
// line's time is before its window_start. A replica that runs nothing reads {} in every window.
func TestEachWindowLineBeginsAtTheTimeOfTheLineBeforeIt(t *testing.T) {
	for _, layout := range []string{layoutScan, layoutRouter} {
		t.Run(layout, func(t *testing.T) {
			environ := prototypeEnvironment(t)
			environ[0] = layoutSetting + "=" + layout
			v, err := readSettings(environ)
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			arm, err := newArm(nil, v, nil, nil, logger, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			began := time.Now().Add(-time.Second)
			windows := &windowCounts{logger: logger, arm: arm, start: began}
			for range 3 {
				windows.log()
			}

			var lines []map[string]any
			for _, line := range logtest.JSONLines(t, logs.String()) {
				if line["msg"] == "fan-out prototype window counts" {
					lines = append(lines, line)
				}
			}
			if len(lines) != 3 {
				t.Fatalf("logged %d window lines, want 3:\n%s", len(lines), logs.String())
			}
			start := began.Format(time.RFC3339Nano)
			for i, line := range lines {
				if line["window_start"] != start {
					t.Fatalf("window line %d starts at %v, want %s, where the window before it ended:\n%s", i, line["window_start"], start, logs.String())
				}
				end, _ := line["time"].(string)
				from, err := time.Parse(time.RFC3339Nano, start)
				if err != nil {
					t.Fatal(err)
				}
				if to, err := time.Parse(time.RFC3339Nano, end); err != nil || to.Before(from) {
					t.Fatalf("window line %d ends at %q, before its window_start %s or no RFC 3339 time (%v)", i, end, start, err)
				}
				if counts, ok := line["window_max_above_checkpoint"].(map[string]any); !ok || !maps.Equal(counts, map[string]any{}) {
					t.Fatalf("window line %d of a replica that runs nothing reads %v, want {}", i, line["window_max_above_checkpoint"])
				}
				start = end
			}
		})
	}
}
