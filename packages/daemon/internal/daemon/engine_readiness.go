package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

var errEngineProjectionUnavailable = wait.Routine(wait.New("Dispatch engine snapshot is not ready"))

func (w *workflowRuntime) engineProjectionReady() bool {
	return w.engineFeed == nil || w.engineProjectionLive.Load()
}

func (w *workflowRuntime) readClaimRun(ctx context.Context, tx pgx.Tx, c supervise.Claim) (record.EngineClaimRun, error) {
	ready := w.engineProjectionReady()
	run, err := record.ReadEngineClaimRun(ctx, tx, w.dispatchProject, c)
	if err == nil && run.Known && (!ready || !w.engineProjectionReady()) {
		err = errEngineProjectionUnavailable
	}
	return run, err
}
