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
		if err != nil || !found || !issue.CurrentForEngineSession(w.dispatchProject, fact.RunEpoch, fact.ModeEpoch) {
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
	failures := make(map[string]int)
	for ctx.Err() == nil {
		var timer *time.Timer
		var retry <-chan time.Time
		if err := w.startEngineRequests(ctx, failures); err != nil {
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

const engineClaimCreateLimit = 3

func (w *workflowRuntime) startEngineRequests(ctx context.Context, failures map[string]int) error {
	var attempts []record.EngineRequestedStart
	var closing []record.EngineRequestedStart
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		attempts, err = record.PendingEngineRequestedStarts(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		closing, err = record.DoneEngineSessionAttempts(ctx, tx, w.dispatchProject)
		return err
	}); err != nil {
		return err
	}
	project, err := claim.ProjectToken(w.dispatchProject)
	if err != nil {
		return err
	}
	var failed error
	for _, attempt := range closing {
		token := claim.Token(attempt.Claim)
		if m, found := w.outbox.supervisor.Machine(token); found && m.View().EngineAttemptID == attempt.ID {
			if err := m.Handle(ctx, supervise.RequestIssueClose{Claim: token, EngineAttemptID: attempt.ID}); err != nil {
				failed = errors.Join(failed, fmt.Errorf("stop engine attempt %s after done: %w", attempt.ID, err))
			}
		} else if attempt.LaunchGeneration == 0 {
			c := attemptClaim(project, attempt)
			if done, err := w.engineAttemptDone(ctx, c, attempt.ID); err != nil {
				failed = errors.Join(failed, err)
			} else if done {
				failed = errors.Join(failed, w.recordEngineEnd(ctx, c, record.SessionEnded, "cancelled"))
			}
		}
	}
	var again map[string]int
	for _, attempt := range attempts {
		createFailed, err := w.startEngineRequest(ctx, project, attempt)
		if createFailed && ctx.Err() == nil {
			failuresSoFar := failures[attempt.ID] + 1
			if failuresSoFar >= engineClaimCreateLimit {
				finishErr := w.recordEngineEnd(ctx, attemptClaim(project, attempt), record.SessionFailed, "start_timeout")
				if finishErr == nil {
					w.log.Warn("could not create a claim for the engine session request", "issue", attempt.Issue, "attempt", attempt.ID)
					continue
				}
				err = errors.Join(err, finishErr)
			}
			if again == nil {
				again = make(map[string]int)
			}
			again[attempt.ID] = failuresSoFar
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("start engine attempt %s: %w", attempt.ID, err))
		}
	}
	clear(failures)
	for id, n := range again {
		failures[id] = n
	}
	return failed
}

func attemptClaim(project string, attempt record.EngineRequestedStart) supervise.Claim {
	return supervise.Claim{Token: claim.Token(attempt.Claim), Project: project, Tree: attempt.Issue, Issue: attempt.Issue,
		Role: claim.Role(attempt.Role), State: supervise.StateQueued,
		Generation: attempt.LaunchGeneration, EngineAttemptID: attempt.ID, EngineOwned: true}
}

func (w *workflowRuntime) startEngineRequest(ctx context.Context, project string, attempt record.EngineRequestedStart) (createFailed bool, err error) {
	c := attemptClaim(project, attempt)
	machine, release, _, err := w.outbox.supervisor.Create(ctx, c, "")
	if err != nil {
		return true, err
	}
	defer release()
	switch machine.View().State {
	case supervise.StateQueued:
		return false, machine.Handle(ctx, supervise.RequestSpawn{Claim: c.Token, EngineAttemptID: attempt.ID})
	case supervise.StateRetired, supervise.StateFailed:
		return false, w.recordEngineEnd(ctx, c, record.SessionFailed, "start_timeout")
	default:
		return false, nil
	}
}
