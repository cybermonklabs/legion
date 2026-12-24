package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *outbox) startRequested(ctx context.Context, row record.OutboxRow, issue record.Issue, payload record.SuperviseRequest) error {
	request := *payload.Request
	if !issue.A2() || issue.Engine.RunEpoch != request.RunEpoch || issue.Engine.ModeEpoch != request.ModeEpoch || record.OutOfWorkflow(issue.Status) {
		r.log.Info("outbox start of a session request of another run, mode or status; finished without acting", "row", row.ID,
			"issue", issue.Key, "request", request.ID, "run_epoch", request.RunEpoch, "mode_epoch", request.ModeEpoch,
			"issue_engine", issue.Engine, "status", issue.Status)
		return nil
	}
	if r.dispatch == nil {
		return errors.New("the start of a session request has no Dispatch client")
	}
	work, err := handle.Resolve(ctx, r.dispatch, handle.Request{Issue: issue.Key, Role: string(payload.Role), RequestID: request.ID,
		RuntimeHandle: request.RuntimeHandle, RunEpoch: request.RunEpoch, ModeEpoch: request.ModeEpoch})
	if errors.Is(err, handle.ErrStale) {
		r.log.Warn("outbox start of a session request whose runtime handle names other work; finished without acting", "row", row.ID,
			"issue", issue.Key, "request", request.ID, "error", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the runtime handle of session request %s of %s: %w", request.ID, issue.Key, err)
	}
	machine, release, found, err := r.supervisor.MachineOf(ctx, payload.Claim)
	if err != nil {
		return fmt.Errorf("read claim %s: %w", payload.Claim, err)
	}
	if release != nil {
		defer release()
	}
	if !found {
		if err := r.provisionWorkspace(ctx, issue); err != nil {
			return err
		}
		var releaseCreated func()
		machine, releaseCreated, _, err = r.supervisor.Create(ctx, supervise.Claim{Token: payload.Claim, Project: r.project, Tree: issue.Tree,
			Issue: issue.Key, Role: payload.Role, State: supervise.StateQueued,
			Request: supervise.SessionRequest{ID: request.ID, RunEpoch: request.RunEpoch, ModeEpoch: request.ModeEpoch}}, "")
		if err != nil {
			return fmt.Errorf("create claim %s: %w", payload.Claim, err)
		}
		defer releaseCreated()
	}
	if machine.Claim().State != supervise.StateQueued {
		return nil
	}
	task := &supervise.RequestDeliver{Claim: payload.Claim, Task: handle.FirstTurn(work), Role: payload.Role, Generation: payload.Generation,
		ID: fmt.Sprintf("%s%d", outboxDeliveryPrefix, row.ID), Row: row.ID}
	if err := machine.StartedBy(ctx, row.ID, task, nil); err != nil {
		return fmt.Errorf("record the start of claim %s: %w", payload.Claim, err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: payload.Claim, Start: supervise.StartWork{Generation: payload.Generation}}); err != nil {
		return fmt.Errorf("start claim %s: %w", payload.Claim, err)
	}
	return nil
}
