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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type engineSessionFactWriter interface {
	PostEngineSessionFact(context.Context, string, engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error)
}

func (w *workflowRuntime) findEngineLaunch(ctx context.Context, c supervise.Claim, finder runtime.EngineLaunchFinder) (runtime.Locator, bool, error) {
	var launch runtime.EngineLaunch
	if c.Issue == "" || c.Role == claim.RoleController {
		return runtime.Locator{}, false, nil
	}
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		attempt, found, err := record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
		if err != nil || !found || attempt.State != record.SessionStarting || attempt.ReceiptAt != nil ||
			attempt.Issue != c.Issue || attempt.Role != string(c.Role) || attempt.LaunchGeneration != c.Generation ||
			attempt.SessionID == "" || (c.Session != "" && attempt.SessionID != c.Session) {
			return err
		}
		issue, found, err := record.ReadEngineIssue(ctx, tx, c.Issue)
		if err != nil || !found || issue.Mode != "a2" || issue.Project != w.dispatchProject ||
			issue.RunEpoch != attempt.RunEpoch || issue.ModeEpoch != attempt.ModeEpoch {
			return err
		}
		if issue.Status == "" || record.OutOfWorkflow(issue.Status) {
			return nil
		}
		launch = runtime.EngineLaunch{Claim: c.Token, Generation: c.Generation,
			AttemptID: attempt.ID, SessionID: attempt.SessionID}
		return nil
	})
	if err != nil || launch.AttemptID == "" {
		return runtime.Locator{}, false, err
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
		issue, found, err := record.ReadEngineIssue(ctx, tx, c.Issue)
		if err != nil || !found || issue.Mode != "a2" {
			return err
		}
		if issue.Status == "" || record.OutOfWorkflow(issue.Status) {
			return supervise.ErrStartLeft
		}
		attempt, found, err = record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
		if err != nil {
			return err
		}
		if !found {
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
		if attempt.CancelDueAt != nil || (attempt.State == record.SessionWanted && attempt.CompletedAt != nil) {
			w.signalEngineWait()
			return supervise.ErrEngineTerminationPending
		}
		if c.SessionLost != "" && attempt.State == record.SessionStarting && attempt.RequestID != "" &&
			attempt.AgentKey != "" && attempt.Cause != record.SessionKeyLost {
			attempt, found, err = record.ReplaceLostEngineSession(ctx, tx, attempt.ID, c.Generation, uuid.NewString())
			if err == nil && !found {
				return supervise.ErrStartLeft
			}
			return err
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
	lossGeneration := attempt.KeyedLossGeneration
	if lossGeneration != nil && !attempt.KeyedLossRecorded {
		notice := attempt
		notice.LaunchGeneration = *lossGeneration
		if err := w.postEngineSessionFact(ctx, notice, record.SessionStarting, record.SessionKeyLost, record.SessionKeyLost); err != nil {
			return start, err
		}
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.MarkEngineKeyedLossRecorded(ctx, tx, attempt.ID, *lossGeneration)
		}); err != nil {
			return start, err
		}
	}
	if lossGeneration == nil || *lossGeneration != attempt.LaunchGeneration {
		if err := w.postEngineSessionFact(ctx, attempt, record.SessionStarting, "starting"); err != nil {
			return start, err
		}
	}
	return runtime.SessionStart{Issue: attempt.Issue, Role: attempt.Role, RequestID: attempt.RequestID,
		AttemptID: attempt.ID, SessionID: attempt.SessionID, RunEpoch: attempt.RunEpoch, Mode: "a2", ModeEpoch: attempt.ModeEpoch,
		RuntimeHandle: attempt.RuntimeHandle, Architect: c.Role == claim.RoleArchitect, AgentKey: attempt.AgentKey}, nil
}

func (w *workflowRuntime) recordEngineReceipt(ctx context.Context, c supervise.Claim) error {
	var attempt record.SessionAttempt
	var found bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		attempt, found, err = record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
		return err
	}); err != nil || !found || attempt.State != record.SessionStarting {
		return err
	}
	if attempt.SessionID != c.Session || attempt.LaunchGeneration != c.Generation {
		return claim.SameAgentRefusal
	}
	if attempt.AgentKey == "" {
		attempt.AgentKey = record.FreshSessionKey(attempt.ID)
	}
	if err := w.postEngineSessionFact(ctx, attempt, record.SessionRunning, "running"); err != nil {
		return err
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := record.RunSessionAttempt(ctx, tx, attempt.ID, c.Generation, c.Session, w.clockNow())
		return err
	}); err != nil {
		return err
	}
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
	var found bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		attempt, found, err = record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
		return err
	}); err != nil || !found {
		return err
	}
	if attempt.LaunchGeneration != c.Generation {
		return nil
	}
	if err := w.postEngineSessionFact(ctx, attempt, state, cause); err != nil {
		return err
	}
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := record.FinishSessionAttempt(ctx, tx, attempt.ID, attempt.LaunchGeneration, state, cause, w.clockNow())
		return err
	})
	if err == nil && attempt.RequestID != "" {
		w.signalEngineWait()
	}
	return err
}

func (w *workflowRuntime) postEngineSessionFact(ctx context.Context, attempt record.SessionAttempt, state, cause string, eventKey ...string) error {
	if w.engineFacts == nil {
		return fmt.Errorf("cannot record engine session fact without the Dispatch engine writer")
	}
	issue, err := w.dispatch.IssueRow(ctx, attempt.Issue)
	if err != nil {
		return err
	}
	identity := attempt.ID + ":" + strconv.FormatUint(attempt.LaunchGeneration, 10) + ":" + state
	for _, key := range eventKey {
		identity += ":" + key
	}
	request := engineevent.EngineSessionFactRequest{
		RequestID: uuid.NewSHA1(uuid.NameSpaceOID, []byte(identity)).String(),
		RunEpoch:  attempt.RunEpoch, ModeEpoch: attempt.ModeEpoch,
		AuthorityEpoch: json.RawMessage("null"), SessionAttempt: attempt.ID, Role: attempt.Role, State: state, Cause: cause,
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		request.ExpectedRevision, err = record.KeepEngineSessionFactRevision(ctx, tx, request.RequestID, attempt.ID, issue.LastSeq)
		return err
	}); err != nil {
		return err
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
