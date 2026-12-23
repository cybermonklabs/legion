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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var requestClaimEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

const engineCancelGrace = 10 * time.Second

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
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, found, err := record.ReadEngineIssue(ctx, tx, fact.IssueKey)
		if err != nil || !found || issue.Mode != "a2" || issue.Status != "in_progress" ||
			issue.RunEpoch != fact.RunEpoch || issue.ModeEpoch != fact.ModeEpoch {
			return err
		}
		a := record.SessionAttempt{ID: uuid.NewString(), Issue: fact.IssueKey, Role: fact.Payload.Role,
			RequestID: fact.Payload.RequestID, RuntimeHandle: fact.Payload.RuntimeHandle, Claim: string(token),
			Revision: issue.Revision, RunEpoch: fact.RunEpoch, ModeEpoch: fact.ModeEpoch, IntentAt: w.clockNow()}
		if fact.Payload.AgentKey != nil {
			a.AgentKey = *fact.Payload.AgentKey
		}
		_, _, err = record.WantSessionAttempt(ctx, tx, a)
		return err
	})
	if err == nil {
		w.signalEngineWait()
	}
	return err
}

func (w *workflowRuntime) settleEngineStarts(ctx context.Context) error {
	var pending []record.SessionAttempt
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pending, err = record.ReadyEngineStarts(ctx, tx, w.dispatchProject)
		return err
	}); err != nil || len(pending) == 0 {
		return err
	}
	project, err := claim.ProjectToken(w.dispatchProject)
	if err != nil {
		return err
	}
	var result error
	for _, attempt := range pending {
		result = errors.Join(result, w.startEngineRequest(ctx, project, attempt))
	}
	return result
}

func (w *workflowRuntime) startEngineRequest(ctx context.Context, project string, attempt record.SessionAttempt) error {
	sup := w.outbox.supervisor
	start := supervise.Claim{Token: claim.Token(attempt.Claim), Project: project, Tree: attempt.Issue,
		Issue: attempt.Issue, Role: claim.Role(attempt.Role), State: supervise.StateQueued}
	cause := attempt.Cause
	if attempt.AgentKey != "" && cause != record.SessionKeyLost {
		var prior record.SessionAttempt
		var found bool
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			prior, found, err = record.PriorKeyedSession(ctx, tx, attempt)
			return err
		}); err != nil {
			return err
		}
		if found {
			held, known, err := sup.deps.Store.ReadClaim(ctx, claim.Token(prior.Claim))
			if err != nil {
				return err
			}
			switch {
			case known && prior.Role == attempt.Role && held.Session == prior.SessionID &&
				(held.State == supervise.StateRetired || held.State == supervise.StateFailed):
				start = held
			default:
				cause = record.SessionKeyLost
			}
		}
	}
	if start.Token != claim.Token(attempt.Claim) || cause != attempt.Cause {
		var routed bool
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			routed, err = record.RouteEngineStart(ctx, tx, attempt.ID, string(start.Token), cause)
			return err
		}); err != nil || !routed {
			return err
		}
	}
	machine, release, _, err := sup.Create(ctx, start, "")
	if err != nil {
		return err
	}
	defer release()
	switch machine.View().State {
	case supervise.StateQueued:
		return machine.Handle(ctx, supervise.RequestSpawn{Claim: start.Token})
	case supervise.StateRetired, supervise.StateFailed:
		return machine.Handle(ctx, supervise.RequestRetry{Claim: start.Token})
	default:
		return nil
	}
}

func (w *workflowRuntime) settleEngineCompletions(ctx context.Context) error {
	// Arm the turn-end signal before reading completions so an end concurrent with
	// this pass is not lost between the read and the supervisor's busy check.
	w.engineReportWork.Store(true)
	var pending []record.SessionAttempt
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pending, err = record.PendingEngineCompletions(ctx, tx, w.dispatchProject)
		return err
	}); err != nil {
		return err
	}
	if len(pending) == 0 {
		w.engineReportWork.Store(false)
		return nil
	}
	var result error
	for _, attempt := range pending {
		result = errors.Join(result, w.completeEngineRequest(ctx, attempt))
	}
	return result
}

func (w *workflowRuntime) completeEngineRequest(ctx context.Context, a record.SessionAttempt) error {
	token := claim.Token(a.Claim)
	machine, release, found, err := w.outbox.supervisor.MachineOf(ctx, token)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("cannot complete attempt %s without its supervised claim", a.ID)
	}
	defer release()
	if err := machine.Handle(ctx, supervise.EngineWorkDone{
		Claim: token, Generation: a.LaunchGeneration, Session: a.SessionID,
	}); err != nil {
		return err
	}
	if machine.View().State != supervise.StateRetired {
		return nil
	}
	// The supervisor normally writes the fact. Boot can also find a retired claim
	// whose previous daemon stopped it before the fact committed.
	return w.recordEngineEnd(ctx, supervise.Claim{Token: token, Issue: a.Issue, Role: claim.Role(a.Role),
		Generation: a.LaunchGeneration, Session: a.SessionID}, record.SessionEnded, "voluntary")
}

func scheduleEngineCancellation(ctx context.Context, tx pgx.Tx, event intake.EngineEvent, requestID, committedAt string, grace time.Duration) error {
	if event.Mode != "a2" {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, committedAt)
	if err != nil {
		return fmt.Errorf("decode cancellation committed_at: %w", err)
	}
	return record.ScheduleEngineCancellation(ctx, tx, event.IssueKey, requestID, event.RunEpoch, event.ModeEpoch, at.Add(grace))
}

func (w *workflowRuntime) settleEngineCancellations(ctx context.Context) (*time.Time, error) {
	var pending []record.SessionAttempt
	var deadline *time.Time
	now := w.clockNow()
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pending, deadline, err = record.PendingEngineCancellations(ctx, tx, w.dispatchProject, now)
		return err
	}); err != nil {
		return nil, err
	}
	var result error
	for _, a := range pending {
		result = errors.Join(result, w.cancelEngineSession(ctx, a))
	}
	return deadline, result
}

func (w *workflowRuntime) cancelEngineSession(ctx context.Context, a record.SessionAttempt) error {
	token := claim.Token(a.Claim)
	machine, release, found, err := w.outbox.supervisor.MachineOf(ctx, token)
	if err != nil {
		return err
	}
	if found && a.LaunchGeneration != 0 {
		defer release()
		if err := machine.Handle(ctx, supervise.RequestTreeClose{Claim: token}); err != nil {
			return err
		}
	} else if found {
		release()
	}
	// A wanted request may never have had a process, and a retired claim may have stopped before
	// the previous daemon finished writing the terminal fact.
	return w.recordEngineEnd(ctx, supervise.Claim{Token: token, Issue: a.Issue, Role: claim.Role(a.Role),
		Generation: a.LaunchGeneration, Session: a.SessionID}, record.SessionEnded, "cancelled")
}
