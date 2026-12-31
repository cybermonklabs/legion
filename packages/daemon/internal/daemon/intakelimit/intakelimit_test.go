package intakelimit

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
)

const intakeCeilingClauseMark = "and nothing is refused"

const (
	intakeFloorDecided  = ", intake's ten-minute floor and not this window:"
	intakeWindowDecided = ":"
)

var intakeHandlerLimitWindows = []struct {
	name          string
	window        time.Duration
	limitSeconds  int
	decidedBy     string
	derived       bool
	windowsClause string
	ceilingClause bool
	level         slog.Level
}{
	{
		name: "the daemon's default window", window: 5 * time.Second,
		limitSeconds: 600, decidedBy: intakeFloorDecided, windowsClause: "this window alone would derive 15s",
		derived: false, ceilingClause: false, level: slog.LevelInfo,
	},
	{
		name: "the last window the floor covers", window: 200 * time.Second,
		limitSeconds: 600, decidedBy: intakeFloorDecided, windowsClause: "this window alone would derive 600s",
		derived: false, ceilingClause: false, level: slog.LevelInfo,
	},
	{
		name: "the first window that derives a limit", window: 201 * time.Second,
		limitSeconds: 603, decidedBy: intakeWindowDecided,
		derived: true, ceilingClause: false, level: slog.LevelInfo,
	},
	{
		name: "the window that derives the ceiling itself", window: 1200 * time.Second,
		limitSeconds: 3600, decidedBy: intakeWindowDecided,
		derived: true, ceilingClause: false, level: slog.LevelInfo,
	},
	{
		name: "the first window above the ceiling", window: 1201 * time.Second,
		limitSeconds: 3603, decidedBy: intakeWindowDecided,
		derived: true, ceilingClause: true, level: slog.LevelWarn,
	},
	{
		name: "the largest window a legion.yaml may carry", window: 2147483 * time.Second,
		limitSeconds: 6442449, decidedBy: intakeWindowDecided,
		derived: true, ceilingClause: true, level: slog.LevelWarn,
	},
}

func TestIntakeHandlerLimitLineNamesBothNumbersAndClausesOnlyAboveTheCeiling(t *testing.T) {
	t.Parallel()
	for _, row := range intakeHandlerLimitWindows {
		t.Run(row.name, func(t *testing.T) {
			cfg := config.Config{WorkerRPCTimeout: row.window}

			line, derived := IntakeHandlerLimitLine(cfg)

			if want := fmt.Sprintf("cut after %ds%s", row.limitSeconds, row.decidedBy); !strings.Contains(line, want) {
				t.Errorf("IntakeHandlerLimitLine(worker_rpc_timeout_seconds=%s) = %q, want it to name the limit and what decided it as %q",
					row.window, line, want)
			}
			if want := fmt.Sprintf("worker_rpc_timeout_seconds (%d)", int(row.window.Seconds())); !strings.Contains(line, want) {
				t.Errorf("IntakeHandlerLimitLine(worker_rpc_timeout_seconds=%s) = %q, want it to name the window as %q",
					row.window, line, want)
			}
			if row.windowsClause != "" && !strings.Contains(line, row.windowsClause) {
				t.Errorf("IntakeHandlerLimitLine(worker_rpc_timeout_seconds=%s) = %q, want it to say what this window alone would derive as %q",
					row.window, line, row.windowsClause)
			}
			if derived != row.derived {
				t.Errorf("IntakeHandlerLimitLine(worker_rpc_timeout_seconds=%s) derived = %v, want %v",
					row.window, derived, row.derived)
			}
			if clause := strings.Contains(line, intakeCeilingClauseMark); clause != row.ceilingClause {
				t.Errorf("IntakeHandlerLimitLine(worker_rpc_timeout_seconds=%s) = %q, ceiling clause (%q) present = %v, want %v",
					row.window, line, intakeCeilingClauseMark, clause, row.ceilingClause)
			}
		})
	}
}

type intakeBootRecord struct {
	Level string `json:"level"`
	Msg   string `json:"msg"`
}

func TestIntakeHandlerLimitBootLineWarnsOnlyAboveTheCeiling(t *testing.T) {
	t.Parallel()
	for _, row := range intakeHandlerLimitWindows {
		t.Run(row.name, func(t *testing.T) {
			cfg := config.Config{WorkerRPCTimeout: row.window}
			logged := &strings.Builder{}

			LogIntakeHandlerLimit(t.Context(),
				slog.New(slog.NewJSONHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug})), cfg)

			written := logged.String()
			var records []intakeBootRecord
			for decoder := json.NewDecoder(strings.NewReader(written)); decoder.More(); {
				var rec intakeBootRecord
				if err := decoder.Decode(&rec); err != nil {
					t.Fatalf("decoding the boot log %q: %v", written, err)
				}
				records = append(records, rec)
			}

			if len(records) != 1 {
				t.Fatalf("logIntakeHandlerLimit(worker_rpc_timeout_seconds=%s) wrote %d records, want exactly one: %q",
					row.window, len(records), written)
			}
			if records[0].Level != row.level.String() {
				t.Errorf("logIntakeHandlerLimit(worker_rpc_timeout_seconds=%s) wrote at %s, want %s: %q",
					row.window, records[0].Level, row.level, written)
			}
			if want, _ := IntakeHandlerLimitLine(cfg); records[0].Msg != want {
				t.Errorf("logIntakeHandlerLimit(worker_rpc_timeout_seconds=%s) message = %q, want %q, IntakeHandlerLimitLine's line with nothing prefixed to it",
					row.window, records[0].Msg, want)
			}
		})
	}
}
