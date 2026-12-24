package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *outbox) prepareSessionRequest(ctx context.Context, row record.OutboxRow, issue record.Issue,
	payload record.SuperviseRequest,
) (record.SuperviseRequest, bool, error) {
	start := *payload.Request
	if !issue.A2() || issue.Engine.RunEpoch != start.RunEpoch || issue.Engine.ModeEpoch != start.ModeEpoch {
		r.log.Info("outbox start of a session request of another run or mode; finished without acting", "row", row.ID,
			"issue", issue.Key, "request", start.ID, "run_epoch", start.RunEpoch, "mode_epoch", start.ModeEpoch, "issue_engine", issue.Engine)
		return payload, false, nil
	}
	if r.dispatch == nil {
		return payload, false, errors.New("the start of a session request has no Dispatch client")
	}
	work, err := handle.Resolve(ctx, r.dispatch, handle.Request{Issue: issue.Key, Role: string(payload.Role), RequestID: start.ID,
		RuntimeHandle: start.RuntimeHandle, RunEpoch: start.RunEpoch, ModeEpoch: start.ModeEpoch})
	if errors.Is(err, handle.ErrStale) {
		r.log.Warn("outbox start of a session request whose runtime handle names other work; finished without acting", "row", row.ID,
			"issue", issue.Key, "request", start.ID, "error", err)
		return payload, false, nil
	}
	if err != nil {
		return payload, false, fmt.Errorf("read the runtime handle of session request %s of %s: %w", start.ID, issue.Key, err)
	}
	payload.Task = handle.FirstTurn(work)
	return payload, true, nil
}

func sessionRequestOf(payload record.SuperviseRequest) supervise.SessionRequest {
	if payload.Request == nil {
		return supervise.SessionRequest{}
	}
	return supervise.SessionRequest{ID: payload.Request.ID, RunEpoch: payload.Request.RunEpoch, ModeEpoch: payload.Request.ModeEpoch}
}
