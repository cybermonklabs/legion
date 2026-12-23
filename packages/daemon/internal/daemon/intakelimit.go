package daemon

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// IntakeHandlerLimitLine is the operator's sentence for the intake handler limit the daemon runs
// with: how long one fact's handling may run before it is cut, which of the two decided that —
// the window (`worker_rpc_timeout_seconds`, which intake takes as its AckWait) or intake's
// ten-minute floor — the reads that window bounds either way, and then, for a limit the window
// derived, what is left for the part nothing bounds, or, for the floor's limit, what the window
// alone would derive. derived is HandlerLimitFor's second answer: true only when the window
// lifted the limit above that floor.
//
// Unlike ProbeBudgetLine, which answers "" when nothing is derived, this returns the sentence for
// every configuration, because the boot writes it at every boot (logIntakeHandlerLimit) — a
// running daemon says its limit whether the floor or the window decided it. Only
// `legion config check` is selective, and it reads derived to decide.
func IntakeHandlerLimitLine(cfg config.Config) (line string, derived bool) {
	line, _, derived = intakeHandlerLimitLine(cfg)
	return line, derived
}

func intakeHandlerLimitLine(cfg config.Config) (line string, aboveCeiling, derived bool) {
	limit, derived := intake.HandlerLimitFor(cfg.WorkerRPCTimeout)
	aboveCeiling = limit > intake.HandlerLimitCeiling
	reads := fmt.Sprintf("worker_rpc_timeout_seconds (%d) bounds each read a review makes — whether its pull request is recorded and its author's repository permission",
		int(cfg.WorkerRPCTimeout.Seconds()))
	if !derived {
		return fmt.Sprintf("intake: one fact's handling is cut after %ds, intake's ten-minute floor and not this window: %s, and this window alone would derive %ds",
			int(limit.Seconds()), reads, intake.WindowsPerLimit*int(cfg.WorkerRPCTimeout.Seconds())), aboveCeiling, derived
	}
	above := ""
	if aboveCeiling {
		above = fmt.Sprintf("; above %ds the cut no longer returns a wedged handler's message to the stream within one operator's look, and nothing is refused",
			int(intake.HandlerLimitCeiling.Seconds()))
	}
	return fmt.Sprintf("intake: one fact's handling is cut after %ds: %s — and one window more is left for the part nothing bounds, the fact's transaction and its wait on the apply lock%s",
		int(limit.Seconds()), reads, above), aboveCeiling, derived
}

func logIntakeHandlerLimit(ctx context.Context, log *slog.Logger, cfg config.Config) {
	line, aboveCeiling, _ := intakeHandlerLimitLine(cfg)
	level := slog.LevelInfo
	if aboveCeiling {
		level = slog.LevelWarn
	}
	log.Log(ctx, level, line)
}
