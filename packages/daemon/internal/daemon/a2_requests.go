package daemon

import (
	"context"
	"encoding/base32"
	"errors"
	"fmt"
	"time"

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
		if err != nil || !found || issue.Mode != "a2" || issue.Status == "" || record.OutOfWorkflow(issue.Status) ||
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
	if attempt.State == record.SessionWanted && attempt.ReceiptAt == nil {
		select {
		case w.engineStartChanged <- struct{}{}:
		default:
		}
	}
	return nil
}

func (w *workflowRuntime) runEngineRequestedStarts(ctx context.Context) {
	for ctx.Err() == nil {
		var timer *time.Timer
		var retry <-chan time.Time
		if err := w.startEngineRequests(ctx); err != nil {
			w.log.Error("could not start a requested engine session", "error", err)
			timer = time.NewTimer(time.Second)
			retry = timer.C
		}
		select {
		case <-ctx.Done():
		case <-w.engineStartChanged:
		case <-retry:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (w *workflowRuntime) startEngineRequests(ctx context.Context) error {
	var attempts []record.EngineRequestedStart
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		attempts, err = record.PendingEngineRequestedStarts(ctx, tx, w.dispatchProject)
		return err
	}); err != nil {
		return err
	}
	project, err := claim.ProjectToken(w.dispatchProject)
	if err != nil {
		return err
	}
	var failed error
	for _, attempt := range attempts {
		if err := w.startEngineRequest(ctx, project, attempt); err != nil {
			failed = errors.Join(failed, fmt.Errorf("start engine attempt %s: %w", attempt.ID, err))
		}
	}
	return failed
}

func (w *workflowRuntime) startEngineRequest(ctx context.Context, project string, attempt record.EngineRequestedStart) error {
	token := claim.Token(attempt.Claim)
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
