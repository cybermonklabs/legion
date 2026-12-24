package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *outbox) startA2(ctx context.Context, row record.OutboxRow, issue record.Issue, payload record.SuperviseRequest) error {
	if record.OutOfWorkflow(issue.Status) {
		r.log.Info("outbox start of an A2 session of an issue that left the workflow; finished without acting", "row", row.ID,
			"issue", issue.Key, "status", issue.Status, "role", payload.Role)
		return nil
	}
	token, _, err := claim.ResolveSlot(r.project, issue.Key, payload.Role, payload.Claim)
	if err != nil {
		return fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
	}
	task := payload.Task
	var request supervise.SessionRequest
	if payload.Request != nil {
		start := *payload.Request
		if !issue.A2() || issue.Engine.RunEpoch != start.RunEpoch || issue.Engine.ModeEpoch != start.ModeEpoch {
			r.log.Info("outbox start of a session request of another run or mode; finished without acting", "row", row.ID,
				"issue", issue.Key, "request", start.ID, "run_epoch", start.RunEpoch, "mode_epoch", start.ModeEpoch, "issue_engine", issue.Engine)
			return nil
		}
		if r.dispatch == nil {
			return errors.New("the start of a session request has no Dispatch client")
		}
		work, err := handle.Resolve(ctx, r.dispatch, handle.Request{Issue: issue.Key, Role: string(payload.Role), RequestID: start.ID,
			RuntimeHandle: start.RuntimeHandle, RunEpoch: start.RunEpoch, ModeEpoch: start.ModeEpoch})
		if errors.Is(err, handle.ErrStale) {
			r.log.Warn("outbox start of a session request whose runtime handle names other work; finished without acting", "row", row.ID,
				"issue", issue.Key, "request", start.ID, "error", err)
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the runtime handle of session request %s of %s: %w", start.ID, issue.Key, err)
		}
		task = handle.FirstTurn(work)
		request = supervise.SessionRequest{ID: start.ID, RunEpoch: start.RunEpoch, ModeEpoch: start.ModeEpoch}
	}
	machine, release, found, err := r.supervisor.MachineOf(ctx, token)
	if err != nil {
		return fmt.Errorf("read claim %s: %w", token, err)
	}
	if release != nil {
		defer release()
	}
	if !found {
		if payload.Request == nil && payload.Role != claim.RoleArchitect {
			r.log.Info("outbox wake of an A2 session whose claim is gone; finished without acting", "row", row.ID, "issue", issue.Key, "claim", token)
			return nil
		}
		if err := r.provisionWorkspace(ctx, issue); err != nil {
			return err
		}
		var releaseCreated func()
		machine, releaseCreated, _, err = r.supervisor.Create(ctx, supervise.Claim{Token: token, Project: r.project, Tree: issue.Tree,
			Issue: issue.Key, Role: payload.Role, State: supervise.StateQueued, Request: request}, "")
		if err != nil {
			return fmt.Errorf("create claim %s: %w", token, err)
		}
		defer releaseCreated()
	} else if payload.Request != nil && machine.Claim().State != supervise.StateQueued {
		return nil
	}
	var deliver *supervise.RequestDeliver
	if task != "" {
		deliver = &supervise.RequestDeliver{Claim: token, Task: task, Role: payload.Role, Generation: payload.Generation,
			ID: fmt.Sprintf("%s%d", outboxDeliveryPrefix, row.ID), Row: row.ID, WaitID: payload.WaitID}
	}
	if err := machine.StartedBy(ctx, row.ID, deliver, nil); err != nil {
		return fmt.Errorf("record the start of claim %s: %w", token, err)
	}
	work := supervise.StartWork{Generation: payload.Generation}
	switch machine.Claim().State {
	case supervise.StateQueued:
		err = machine.Handle(ctx, supervise.RequestSpawn{Claim: token, Start: work})
	case supervise.StateSuspended:
		err = machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: fmt.Sprintf("start row %d of %s", row.ID, issue.Key), Start: work})
	case supervise.StateFailed, supervise.StateRetired:
		err = machine.Handle(ctx, supervise.RequestRetry{Claim: token, Start: work})
	}
	if err != nil {
		return fmt.Errorf("start claim %s: %w", token, err)
	}
	if deliver != nil {
		if err := machine.Handle(ctx, *deliver); err != nil {
			return fmt.Errorf("deliver to claim %s: %w", token, err)
		}
	}
	return nil
}
