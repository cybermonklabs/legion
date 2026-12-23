package githubrate

import (
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// processStartChild tells the child process to write three readings to standard output.
const processStartChild = "GITHUBRATE_PROCESS_START_CHILD"

// Readings with the same host name must distinguish two runs. All three lines in a run, including
// a failed reading and a reading with multiple windows, must name that process's own start.
func TestEachProcessNamesItsStart(t *testing.T) {
	if os.Getenv(processStartChild) == "1" {
		log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
		reading := Reading{Program: "dispatch", Process: "dispatch-0", Error: "a line of this process"}
		Write(log, reading)
		reading.Error = ""
		reset := time.Unix(1_900_000_000, 0)
		reading.Core = Bucket{Used: 1, Limit: 5000, Reset: reset}
		reading.CoreWindows = []Window{{Used: 1, Limit: 5000, Reset: reset}}
		Write(log, reading)
		reading.CoreWindows = append(reading.CoreWindows, Window{Used: 2, Limit: 5000, Reset: reset.Add(30 * time.Minute)})
		Write(log, reading)
		return
	}
	var starts []string
	for range 2 {
		begun := time.Now()
		command := exec.Command(os.Args[0], "-test.run=^TestEachProcessNamesItsStart$", "-test.count=1")
		command.Env = append(os.Environ(), processStartChild+"=1")
		out, err := command.Output()
		if err != nil {
			t.Fatalf("run a process of this test: %v\n%s", err, out)
		}
		ended := time.Now()
		var named []string
		for _, line := range strings.Split(string(out), "\n") {
			if !strings.HasPrefix(line, "{") {
				continue // the test binary's own PASS line
			}
			var record map[string]any
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatalf("a line is not JSON: %q: %v", line, err)
			}
			started, _ := record["process_started_at"].(string)
			named = append(named, started)
		}
		if len(named) != 3 {
			t.Fatalf("a process wrote %d lines, want three readings:\n%s", len(named), out)
		}
		for _, started := range named {
			if started != named[0] {
				t.Fatalf("one process's lines name the starts %q, want one start on every line", named)
			}
		}
		at, err := time.Parse(time.RFC3339Nano, named[0])
		if err != nil {
			t.Fatalf("process_started_at %q is no RFC 3339 time: %v", named[0], err)
		}
		if at.Before(begun) || at.After(ended) {
			t.Fatalf("process_started_at %s is outside the process's life, %s to %s", at.Format(time.RFC3339Nano),
				begun.UTC().Format(time.RFC3339Nano), ended.UTC().Format(time.RFC3339Nano))
		}
		starts = append(starts, named[0])
	}
	if starts[0] == starts[1] {
		t.Fatalf("two processes with one host name both name the start %s", starts[0])
	}
}
