package builder

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEngineTraceUploadsBeforeEngineExitAndKeepsInterruptedStart(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	ack := filepath.Join(dir, "parse-receipt")
	cmd := exec.CommandContext(ctx, "sh", "-eu", "-c", `
		printf '%s\n' '{"event":"start","phase":"parse","wallMs":0}' >> "$CODEGRAPH_TRACE_SHARED_PHASES"
		printf '%s\n' '{"phase":"parse","wallMs":240,"cpuMicros":70,"parsedFiles":19}' >> "$CODEGRAPH_TRACE_SHARED_PHASES"
		while [ ! -e "$1" ]; do sleep 0.01; done
		printf '%s\n' '{"event":"start","phase":"resolve-and-link","wallMs":0}' >> "$CODEGRAPH_TRACE_SHARED_PHASES"
		exec sleep 30`, "trace-fixture", ack)
	var received []enginePhase
	commandErr, traceErr := runTracedEngine(ctx, cmd, filepath.Join(dir, "trace"), func(_ context.Context, phase enginePhase) error {
		received = append(received, phase)
		if phase.Name == "parse" && phase.Event == "complete" {
			return os.WriteFile(ack, nil, 0600)
		}
		if phase.Name == "resolve-and-link" && phase.Event == "start" {
			cancel()
		}
		return nil
	})
	if commandErr == nil || traceErr != nil {
		t.Fatalf("interrupted engine (command=%v trace=%v), want only a command error", commandErr, traceErr)
	}
	if len(received) != 3 || received[0].Name != "parse" || received[0].Event != "start" ||
		received[1].Name != "parse" || received[1].Event != "complete" ||
		received[1].WallSeconds != 0.24 || received[1].Counts["parsedFiles"] != 19 ||
		received[2].Name != "resolve-and-link" || received[2].Event != "start" || received[2].WallSeconds != 0 {
		t.Fatalf("uploaded phases = %+v, want a parse pair followed by an unmatched resolve start", received)
	}
}

func TestEngineTraceRejectsSuccessfulCommandWithUnusableEvidence(t *testing.T) {
	t.Parallel()
	for name, trace := range map[string]string{
		"missing all phases": "",
		"unmatched start":    "{\"event\":\"start\",\"phase\":\"parse\",\"wallMs\":0}\n",
		"legacy end only":    "{\"phase\":\"parse\",\"wallMs\":100}\n",
		"path in event":      "{\"event\":\"start\",\"phase\":\"parse\",\"wallMs\":0,\"fixture\":\"/secret.txt\"}\n",
		"path as name":       "{\"event\":\"start\",\"phase\":\"src/secret.ts\",\"wallMs\":0}\n",
		"negative timing":    "{\"event\":\"start\",\"phase\":\"parse\",\"wallMs\":-1}\n",
		"partial input":      "{\"event\":\"start\",\"phase\":\"parse\",\"wallMs\":0}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "-eu", "-c", `printf '%s' "$1" >> "$CODEGRAPH_TRACE_SHARED_PHASES"`, "trace-fixture", trace)
			var received []enginePhase
			_, traceErr := runTracedEngine(ctx, cmd, filepath.Join(t.TempDir(), "trace"), func(_ context.Context, phase enginePhase) error {
				received = append(received, phase)
				return nil
			})
			if traceErr == nil || !strings.Contains(traceErr.Error(), "UNKNOWN") {
				t.Fatalf("trace error = %v, want UNKNOWN", traceErr)
			}
			for _, event := range received {
				if event.Name != "parse" || event.Event != "start" {
					t.Fatalf("invalid evidence reached upload: %+v", event)
				}
			}
		})
	}
}
