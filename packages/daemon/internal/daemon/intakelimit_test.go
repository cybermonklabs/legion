package daemon

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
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

// IntakeHandlerLimitLine names the limit one fact's handling is cut at, which of the two decided
// it, the key and value it was derived from, and — only above intake.HandlerLimitCeiling — the
// clause saying the cut no longer returns a wedged handler's message while an operator is still
// looking. This row holds all four over the windows that decide them, and `derived`, the answer
// `legion config check` prints on.
//
// The sentence is not read back whole here. `packages/daemon/cmd/legion/intakelimit_test.go`
// asserts it character for character at one window, because what an operator reads is that row's
// deliverable; a second verbatim copy would have to be edited twice for one change of wording.
// It asserts the derived shape alone, though, so the floor's shape — every default deployment's,
// logged at every boot — is held here and nowhere else. What this row holds is what one window
// cannot show: both numbers, which of the two decided the limit, `derived` and the clause,
// across the windows where each of them turns over.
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

// logIntakeHandlerLimit writes that same sentence at every boot, whether the floor or the window
// decided the limit, and raises it to Warn only above the ceiling. This row holds the level over
// the same windows, that exactly one record goes out for each of them — the floor's windows
// included, since a running daemon says its limit either way — and that the message is
// IntakeHandlerLimitLine's own line with nothing prefixed to it. That last one is what keeps the
// boot log and `legion config check` saying the same words, and it is the assertion that
// fails if someone puts `daemon: ` in front of a sentence that already begins `intake: `. The
// message is compared against IntakeHandlerLimitLine rather than written out, because the two
// surfaces agreeing is the property, not the wording, which the cmd row asserts.
//
// The records come back from a JSON handler over a buffer, as this package's other log rows read
// theirs (TestTheBootLogNamesTheDerivedProbeBudgetOnlyWhenItIsDerived): one JSON object per
// record gives the count, `level` and `msg` give both fields exactly, and there is no handler of
// this file's own to keep correct. The handler is at Debug so that nothing is dropped by level
// before the row reads it.
func TestIntakeHandlerLimitBootLineWarnsOnlyAboveTheCeiling(t *testing.T) {
	t.Parallel()
	for _, row := range intakeHandlerLimitWindows {
		t.Run(row.name, func(t *testing.T) {
			cfg := config.Config{WorkerRPCTimeout: row.window}
			logged := &strings.Builder{}

			logIntakeHandlerLimit(t.Context(),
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
