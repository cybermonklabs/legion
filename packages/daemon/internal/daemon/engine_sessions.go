package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/enginefault"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type engineSessionFactWriter interface {
	PostEngineSessionFact(context.Context, string, engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error)
}

func (w *workflowRuntime) attachEngineSessionHooks(deps *supervise.Deps) {
	deps.CheckEngineLaunch = w.checkEngineLaunch
	deps.CheckEngineDelivery = w.checkEngineDelivery
	deps.PrepareEngineLaunch = w.prepareEngineLaunch
	deps.RecordEngineReceipt = w.recordEngineReceipt
	deps.RecordClaimEnd = w.recordClaimEnd
}

func (w *workflowRuntime) findEngineLaunch(ctx context.Context, c supervise.Claim, finder runtime.EngineLaunchFinder) (runtime.LocatedEngineLaunch, bool, error) {
	var launch runtime.EngineLaunch
	if c.Issue == "" || c.Role == claim.RoleController {
		return runtime.LocatedEngineLaunch{}, false, nil
	}
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := record.ReadEngineClaimRun(ctx, tx, w.dispatchProject, c)
		if err != nil {
			return err
		}
		attempt := run.Attempt
		if !run.Current || attempt.State != record.SessionStarting || attempt.ReceiptAt != nil ||
			attempt.LaunchGeneration != c.Generation || attempt.SessionID == "" || (c.Session != "" && attempt.SessionID != c.Session) {
			return nil
		}
		launch = runtime.EngineLaunch{Claim: c.Token, Generation: c.Generation,
			AttemptID: attempt.ID, SessionID: attempt.SessionID}
		return nil
	})
	if err != nil || launch.AttemptID == "" {
		return runtime.LocatedEngineLaunch{}, false, err
	}
	return finder.FindEngineLaunch(ctx, launch)
}

func (w *workflowRuntime) prepareEngineLaunch(ctx context.Context, c supervise.Claim) (runtime.SessionStart, error) {
	var start runtime.SessionStart
	if c.Issue == "" || c.Role == claim.RoleController {
		return start, nil
	}
	var attempt record.SessionAttempt
	var replacementRevision int64
	var replacing bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := record.ReadEngineClaimRun(ctx, tx, w.dispatchProject, c)
		if err != nil {
			return err
		}
		if !run.Current {
			return supervise.ErrStartLeft
		}
		if !run.Projected {
			return nil
		}
		issue := run.Issue
		if issue.Mode == "a1" {
			start = runtime.SessionStart{Issue: c.Issue, Role: string(c.Role), Mode: "a1",
				RunEpoch: issue.RunEpoch, ModeEpoch: issue.ModeEpoch, Architect: c.Role == claim.RoleArchitect}
			return nil
		}
		attempt = run.Attempt
		var found bool
		if run.Attempt.ID == "" {
			if c.Role != claim.RoleArchitect {
				return supervise.ErrStartLeft
			}
			attempt, _, err = record.WantSessionAttempt(ctx, tx, record.SessionAttempt{ID: uuid.NewString(),
				Issue: c.Issue, Revision: issue.Revision, RunEpoch: issue.RunEpoch, ModeEpoch: issue.ModeEpoch,
				Role: string(c.Role), Claim: string(c.Token), IntentAt: w.clockNow()})
			if err != nil {
				return err
			}
		}
		if attempt.RunEpoch != issue.RunEpoch || attempt.ModeEpoch != issue.ModeEpoch {
			return supervise.ErrStartLeft
		}
		if attempt.ReceiptAt != nil && attempt.LaunchGeneration < c.Generation {
			replacing, replacementRevision = true, issue.Revision
			return nil
		}
		session := attempt.SessionID
		if session == "" {
			session = c.Session
		}
		if session == "" {
			session = uuid.NewString()
		}
		attempt, found, err = record.StartSessionAttempt(ctx, tx, attempt.ID, c.Generation, session)
		if err != nil {
			return err
		}
		if !found {
			return supervise.ErrStartLeft
		}
		return nil
	}); err != nil {
		return start, err
	}
	if attempt.ID == "" {
		return start, nil
	}
	if replacing {
		if err := w.postEngineSessionFact(ctx, attempt, record.SessionFailed, "process_lost"); err != nil {
			return start, err
		}
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.ReplaceSessionAttempt(ctx, tx, attempt, uuid.NewString(), replacementRevision, w.clockNow())
		}); err != nil {
			return start, err
		}
		return w.prepareEngineLaunch(ctx, c)
	}
	enginefault.Crash(enginefault.AfterIntent)
	if err := w.postEngineSessionFact(ctx, attempt, record.SessionStarting, "starting"); err != nil {
		return start, err
	}
	return runtime.SessionStart{Issue: attempt.Issue, Role: attempt.Role, RequestID: attempt.RequestID,
		AttemptID: attempt.ID, SessionID: attempt.SessionID, RunEpoch: attempt.RunEpoch, Mode: "a2", ModeEpoch: attempt.ModeEpoch,
		RuntimeHandle: attempt.RuntimeHandle, Architect: c.Role == claim.RoleArchitect, AgentKey: attempt.AgentKey,
		AuthorityEpoch: attempt.AuthorityEpoch}, nil
}

func (w *workflowRuntime) recordEngineReceipt(ctx context.Context, c supervise.Claim) error {
	if c.Issue == "" || c.Role == claim.RoleController {
		return nil
	}
	var attempt record.SessionAttempt
	var running bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := record.ReadEngineClaimRun(ctx, tx, w.dispatchProject, c)
		if err != nil {
			return err
		}
		if !run.ReceiptCurrent {
			if enginefault.SkipReceiptEpoch() {
				return nil
			}
			return claim.SameAgentRefusal
		}
		attempt = run.Attempt
		if !run.Projected || run.Issue.Mode != "a2" {
			return nil
		}
		if attempt.State != record.SessionStarting {
			return nil
		}
		if attempt.AgentKey == "" {
			attempt.AgentKey = record.FreshSessionKey(attempt.ID)
		}
		running = true
		return nil
	}); err != nil || !running {
		return err
	}
	if err := w.postEngineSessionFact(ctx, attempt, record.SessionRunning, "running"); err != nil {
		return err
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := record.ReadEngineClaimRun(ctx, tx, w.dispatchProject, c)
		if err != nil {
			return err
		}
		if !run.ReceiptCurrent || run.Attempt.ID != attempt.ID {
			return claim.SameAgentRefusal
		}
		_, ran, err := record.RunSessionAttempt(ctx, tx, attempt.ID, c.Generation, c.Session, w.clockNow())
		if err == nil && !ran {
			return claim.SameAgentRefusal
		}
		return err
	}); err != nil {
		return err
	}
	enginefault.Crash(enginefault.AfterReceipt)
	if attempt.RequestID != "" {
		w.signalEngineWait()
	}
	return nil
}

func (w *workflowRuntime) recordClaimEnd(ctx context.Context, c supervise.Claim, kind supervise.ClaimEndKind) error {
	switch kind {
	case supervise.ClaimEndFailed:
		cause := "process_lost"
		if c.FailureCause == supervise.CauseNeverRegistered || c.FailureCause == supervise.CauseLaunchRefused {
			cause = "start_timeout"
		}
		return w.recordEngineEnd(ctx, c, record.SessionFailed, cause)
	case supervise.ClaimEndStaleHandle:
		return w.recordEngineEnd(ctx, c, record.SessionFailed, "stale_handle")
	case supervise.ClaimEndStopped:
		return w.recordEngineEnd(ctx, c, record.SessionEnded, "cancelled")
	case supervise.ClaimEndExited:
		return w.recordEngineEnd(ctx, c, record.SessionEnded, "voluntary")
	default:
		return fmt.Errorf("unknown claim end kind %d", kind)
	}
}

func (w *workflowRuntime) recordEngineEnd(ctx context.Context, c supervise.Claim, state, cause string) error {
	if c.Issue == "" || c.Role == claim.RoleController {
		return nil
	}
	var attempt record.SessionAttempt
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := record.ReadEngineClaimRun(ctx, tx, w.dispatchProject, c)
		if err != nil || run.Attempt.ID == "" {
			return err
		}
		if run.Attempt.LaunchGeneration != c.Generation || (c.Session != "" && c.Session != run.Attempt.SessionID) {
			return nil
		}
		if run.Projected && !run.Current {
			return nil
		}
		attempt = run.Attempt
		return nil
	}); err != nil || attempt.ID == "" {
		return err
	}
	if err := w.postEngineSessionFact(ctx, attempt, state, cause); err != nil {
		return err
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := record.FinishSessionAttempt(ctx, tx, attempt.ID, attempt.LaunchGeneration, state, cause, w.clockNow())
		return err
	})
}

func (w *workflowRuntime) postEngineSessionFact(ctx context.Context, attempt record.SessionAttempt, state, cause string, eventKey ...string) error {
	if w.engineFacts == nil {
		return fmt.Errorf("cannot record engine session fact without the Dispatch engine writer")
	}
	identity := attempt.ID + ":" + strconv.FormatUint(attempt.LaunchGeneration, 10) + ":" + state
	if state == record.SessionFailed || state == record.SessionEnded {
		identity += ":" + cause
	}
	for _, key := range eventKey {
		identity += ":" + key
	}
	request := engineevent.EngineSessionFactRequest{
		RequestID: uuid.NewSHA1(uuid.NameSpaceOID, []byte(identity)).String(),
		RunEpoch:  attempt.RunEpoch, ModeEpoch: attempt.ModeEpoch, ExpectedRevision: attempt.Revision,
		AuthorityEpoch: json.RawMessage("null"), SessionAttempt: attempt.ID, Role: attempt.Role, State: state, Cause: cause,
	}
	if attempt.RequestID != "" {
		request.RequestIDOfSession = &attempt.RequestID
	}
	if attempt.SessionID != "" {
		request.SessionID = &attempt.SessionID
	}
	if attempt.AgentKey != "" {
		request.AgentKey = &attempt.AgentKey
	}
	answer, err := w.engineFacts.PostEngineSessionFact(ctx, attempt.Issue, request)
	if err != nil {
		return err
	}
	if answer.Answer != "committed" {
		reason := answer.Answer
		if answer.Reason != nil {
			reason = *answer.Reason
		}
		return fmt.Errorf("Dispatch did not record %s for attempt %s: %s", state, attempt.ID, reason)
	}
	return nil
}
