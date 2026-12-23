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
	project, err := claim.ProjectToken(w.dispatchProject)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(fact.Payload.RequestID)
	if err != nil {
		return err
	}
	token, err := claim.AgentToken(project, fact.IssueKey, claim.Agent("req-"+requestClaimEncoding.EncodeToString(id[:])))
	if err != nil {
		return err
	}
	var attempt record.SessionAttempt
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, found, err := record.ReadEngineIssue(ctx, tx, fact.IssueKey)
		if err != nil || !found || issue.Mode != "a2" || record.OutOfWorkflow(issue.Status) ||
			issue.RunEpoch != fact.RunEpoch || issue.ModeEpoch != fact.ModeEpoch {
			return err
		}
		a := record.SessionAttempt{ID: uuid.NewString(), Issue: fact.IssueKey, Role: fact.Payload.Role,
			RequestID: fact.Payload.RequestID, RuntimeHandle: fact.Payload.RuntimeHandle, Claim: string(token),
			Revision: issue.Revision, RunEpoch: fact.RunEpoch, ModeEpoch: fact.ModeEpoch, IntentAt: w.clockNow()}
		if fact.Payload.AgentKey != nil {
			a.AgentKey = *fact.Payload.AgentKey
		}
		attempt, _, err = record.WantSessionAttempt(ctx, tx, a)
		return err
	}); err != nil {
		return err
	}
	if attempt.State != record.SessionWanted || attempt.RequestID != fact.Payload.RequestID {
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
