package intakelimit

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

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

func LogIntakeHandlerLimit(ctx context.Context, log *slog.Logger, cfg config.Config) {
	line, aboveCeiling, _ := intakeHandlerLimitLine(cfg)
	level := slog.LevelInfo
	if aboveCeiling {
		level = slog.LevelWarn
	}
	log.Log(ctx, level, line)
}
