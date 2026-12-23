package daemon

import (
	"context"
	"encoding/base32"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var requestClaimEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

func (w *workflowRuntime) applyA2SessionRequest(ctx context.Context, fact *engineevent.WorkSessionRequestedEngine) error {
	if fact.Project != w.dispatchProject || fact.Mode != "a2" {
		return nil
	}
	return w.wantA2Session(ctx, engineevent.EngineSnapshotSessionRequest{
		RequestID: fact.Payload.RequestID, IssueKey: fact.IssueKey, Role: fact.Payload.Role,
		RuntimeHandle: &fact.Payload.RuntimeHandle, AgentKey: fact.Payload.AgentKey,
		State: "open", RunEpoch: fact.RunEpoch, ModeEpoch: fact.ModeEpoch,
	})
}

func (w *workflowRuntime) wantA2Session(ctx context.Context, request engineevent.EngineSnapshotSessionRequest) error {
	if request.State != "open" || request.RuntimeHandle == nil {
		return nil
	}
	if !w.engineProjectionReady() {
		return errEngineProjectionUnavailable
	}
	project, err := claim.ProjectToken(w.dispatchProject)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(request.RequestID)
	if err != nil {
		return err
	}
	token, err := claim.AgentToken(project, request.IssueKey, claim.Agent("req-"+requestClaimEncoding.EncodeToString(id[:])))
	if err != nil {
		return err
	}
	var attempt record.SessionAttempt
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, found, err := record.ReadEngineIssue(ctx, tx, request.IssueKey)
		if err != nil || !found || issue.Mode != "a2" || issue.Status != "in_progress" ||
			issue.RunEpoch != request.RunEpoch || issue.ModeEpoch != request.ModeEpoch {
			return err
		}
		a := record.SessionAttempt{ID: uuid.NewString(), Issue: request.IssueKey, Role: request.Role,
			RequestID: request.RequestID, RuntimeHandle: *request.RuntimeHandle, Claim: string(token),
			Revision: issue.Revision, RunEpoch: request.RunEpoch, ModeEpoch: request.ModeEpoch, IntentAt: w.clockNow()}
		if request.AgentKey != nil {
			a.AgentKey = *request.AgentKey
		}
		attempt, _, err = record.WantSessionAttempt(ctx, tx, a)
		return err
	}); err != nil {
		return err
	}
	if attempt.State != record.SessionWanted || attempt.RequestID != request.RequestID {
		return nil
	}
	machine, release, _, err := w.outbox.supervisor.Create(ctx, supervise.Claim{Token: token, Project: project,
		Tree: attempt.Issue, Issue: attempt.Issue, Role: claim.Role(attempt.Role), State: supervise.StateQueued}, "")
	if err != nil {
		return err
	}
	defer release()
	if machine.View().State != supervise.StateQueued {
		return nil
	}
	return machine.Handle(ctx, supervise.RequestSpawn{Claim: token})
}
