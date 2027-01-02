package paneusertest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

const traceEnv = "LEGION_PANEUSERTEST_TRACE"

// TraceEvent is one line of a trace file: what happened, when on CLOCK_MONOTONIC, in which
// process, and the values recorded with it.
type TraceEvent struct {
	Event string         `json:"event"`
	Mono  int64          `json:"mono_ns"`
	PID   int            `json:"pid"`
	With  map[string]any `json:"with,omitempty"`
}

// Monotonic reads CLOCK_MONOTONIC in nanoseconds. Every process of one machine reads the same
// clock, so the events that a test and its children record share one timeline.
func Monotonic() int64 {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &now); err != nil {
		panic(fmt.Sprintf("paneusertest: read CLOCK_MONOTONIC: %v", err))
	}
	return now.Nano()
}

// MonotonicOf places at on CLOCK_MONOTONIC. at must carry Go's monotonic reading, as a time from
// time.Now and the times derived from it with Add do.
func MonotonicOf(at time.Time) int64 {
	now := time.Now()
	return Monotonic() + int64(at.Sub(now))
}

// Record appends one event at mono to the trace file at path, as one JSON line in one write.
func Record(path, event string, mono int64, with map[string]any) error {
	line, err := json.Marshal(TraceEvent{Event: event, Mono: mono, PID: os.Getpid(), With: with})
	if err != nil {
		return fmt.Errorf("the trace event %s: %w", event, err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("open the trace %s: %w", path, err)
	}
	_, err = file.Write(append(line, '\n'))
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return fmt.Errorf("write the trace event %s to %s: %w", event, path, err)
	}
	return nil
}

// ReadTrace reads every event of the trace file at path in the order they were written.
func ReadTrace(path string) ([]TraceEvent, error) {
	read, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var events []TraceEvent
	lines := bufio.NewScanner(bytes.NewReader(read))
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var event TraceEvent
		if err := json.Unmarshal(lines.Bytes(), &event); err != nil {
			return events, fmt.Errorf("the trace %s holds the line %q: %w", path, lines.Text(), err)
		}
		events = append(events, event)
	}
	return events, lines.Err()
}

// StandInTraced is StandIn whose end records in the trace file at trace when its process started,
// when it read its request, when paneuser.EndSession returned and when it answered.
func StandInTraced(t *testing.T, account paneuser.Account, body, trace string) *Helper {
	t.Helper()
	end := "export " + traceEnv + "=" + shellprefix.Literal(trace) + "\n" + realEnd(t, procgroup.StopGraceNow(), procgroup.WaitDelayNow())
	return standIn(t, account, "", end, body, 0, 0)
}

// PID is the pid the stand-in helper wrote as it started; false before it wrote one.
func (h *Helper) PID() (int, bool) {
	return PIDIn(h.pids)
}

func recordEnd(event string, with map[string]any) {
	trace := os.Getenv(traceEnv)
	if trace == "" {
		return
	}
	if run, wait, err := SchedStat(); err == nil && with != nil {
		with["run_ns"], with["wait_ns"] = run, wait
	}
	if err := Record(trace, event, Monotonic(), with); err != nil {
		fmt.Fprintf(os.Stderr, "the stand-in end could not record %s: %v\n", event, err)
	}
}

func recordEndStarted() {
	if os.Getenv(traceEnv) == "" {
		return
	}
	started, err := processStart()
	if err != nil {
		fmt.Fprintf(os.Stderr, "the stand-in end could not read its own start: %v\n", err)
		return
	}
	if err := Record(os.Getenv(traceEnv), "end_process_started", started, map[string]any{"resolution_ns": int64(time.Second / clockTicks), "read_at_mono_ns": Monotonic()}); err != nil {
		fmt.Fprintf(os.Stderr, "the stand-in end could not record its start: %v\n", err)
	}
}

const clockTicks = 100
