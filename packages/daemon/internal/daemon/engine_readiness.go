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

func (w *workflowRuntime) engineClaimRunCurrent(ctx context.Context, tx pgx.Tx, c supervise.Claim) (bool, error) {
	if w.engineProjectionReady() {
		return engineClaimRunCurrent(ctx, tx, c)
	}
	err := checkClaimWithoutEngineProjection(ctx, tx, c)
	return err == nil, err
}

func checkClaimWithoutEngineProjection(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	owns, err := record.EngineOwnsIssue(ctx, tx, c.Issue)
	if err != nil {
		return err
	}
	if owns {
		return errEngineProjectionUnavailable
	}
	found, err := record.EngineAttemptIdentifiesClaim(ctx, tx, string(c.Token), c.Session, c.Generation)
	if err != nil {
		return err
	}
	if found {
		return errEngineProjectionUnavailable
	}
	return nil
}
