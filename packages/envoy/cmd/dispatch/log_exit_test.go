package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestABootThatEndsAfterTheLogStartedWritesWhatTheLogQueued checks the first mark on a refused boot.
func TestABootThatEndsAfterTheLogStartedWritesWhatTheLogQueued(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{
		"DISPATCH_PPROF_PORT": strconv.Itoa(refusedDispatchPort(t)),
		"GOMAXPROCS":          "1",
	}})
	p.WaitExit(t, "the start the taken pprof port refuses")
	out := p.Output.String()
	if code := p.Cmd.ProcessState.ExitCode(); code != 1 || !strings.Contains(out, "DISPATCH_PPROF_PORT: listen on") {
		t.Fatalf("Dispatch exited %d, want 1 refusing the taken pprof port:\n%s", code, out)
	}
	marks := 0
	for _, line := range eventLinesOf(out) {
		if line.fields["event"] == "envoy.mark" && line.fields["program"] == "dispatch" {
			marks++
		}
	}
	if marks != 1 {
		t.Fatalf("Dispatch wrote %d marks of its Log before the exit, want its first:\n%s", marks, out)
	}
}

type keptLine struct {
	raw    string
	fields map[string]any
}

func eventLinesOf(output string) []keptLine {
	var lines []keptLine
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) != nil {
			continue
		}
		event, _ := fields["event"].(string)
		if _, stamped := fields["lifetime_id"]; !stamped || !strings.HasPrefix(event, "envoy.") {
			continue
		}
		lines = append(lines, keptLine{raw: line, fields: fields})
	}
	return lines
}
