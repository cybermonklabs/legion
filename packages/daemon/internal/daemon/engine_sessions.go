package daemon

import (
	"context"
	"encoding/json"
	"errors"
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

func (w *workflowRuntime) attachEngineSessionHooks(deps *supervise.Deps) {
	if w.pool == nil {
		return
	}
	if w.outbox != nil {
		w.outbox.recordEngineTerminal = w.recordEngineTerminal
	}
	deps.PrepareEngineLaunch = w.prepareEngineLaunch
	deps.ReadEngineClaim = w.readEngineClaim
	deps.RestartEngineClaim = w.restartEngineClaim
	deps.RecordEngineReceipt = w.recordEngineReceipt
	deps.EngineAttemptDone = w.engineAttemptDone
	deps.RecordClaimEnd = w.recordClaimEnd
}

func (w *workflowRuntime) readEngineClaim(ctx context.Context, c supervise.Claim) (supervise.EngineClaim, error) {
	_, found, err := w.ensureIssueAuthority(ctx, c.Issue)
	if err != nil || !found {
		return supervise.EngineClaim{}, err
	}
	var intent supervise.EngineClaim
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, found, err := record.ReadEngineIssue(ctx, tx, c.Issue)
		if err != nil || !found {
			return err
		}
		attempt, _, err := record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
		if err != nil {
			return err
		}
		if !attemptOfClaim(attempt, c) {
			attempt = record.SessionAttempt{}
		}
		intent = engineClaimOf(w.dispatchProject, issue, attempt)
		return nil
	})
	return intent, err
}

func (w *workflowRuntime) restartEngineClaim(ctx context.Context, c supervise.Claim, intent supervise.EngineClaim) (string, error) {
	id := intent.AttemptID
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		a, found, err := record.ReadSessionAttempt(ctx, tx, id)
		if err != nil || !found || !attemptOfClaim(a, c) || a.LaunchGeneration != intent.Generation || a.EndedAt != nil {
			return err
		}
		issue, found, err := record.ReadEngineIssue(ctx, tx, a.Issue)
		if err != nil || !found || !issue.CurrentForEngineSession(w.dispatchProject, a.RunEpoch, a.ModeEpoch) {
			return err
		}
		if a.ReceiptAt == nil {
			return record.RequeueEngineLaunch(ctx, tx, a.ID, a.LaunchGeneration)
		}
		id = uuid.NewString()
		return record.ReplaceSessionAttempt(ctx, tx, a, id, issue.Revision, w.clockNow())
	})
	if err == nil && id != intent.AttemptID {
		w.wakeOutbox(c.Issue, record.OutboxKindEngineSessionTerminal)
	}
	return id, err
}

func (w *workflowRuntime) findEngineLaunch(ctx context.Context, c supervise.Claim, finder runtime.EngineLaunchFinder) (runtime.LocatedEngineLaunch, bool, error) {
	var launch runtime.EngineLaunch
	if c.EngineAttemptID == "" {
		return runtime.LocatedEngineLaunch{}, false, nil
	}
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		attempt, found, err := record.ReadSessionAttempt(ctx, tx, c.EngineAttemptID)
		if err != nil || !found || attempt.EndedAt != nil || !attemptOfClaim(attempt, c) ||
			attempt.LaunchGeneration != c.Generation || attempt.SessionID == "" || (c.Session != "" && attempt.SessionID != c.Session) {
			return err
		}
		issue, found, err := record.ReadEngineIssue(ctx, tx, c.Issue)
		if err != nil || !found || !engineClaimOf(w.dispatchProject, issue, attempt).Matches(c) {
			return err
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
	if _, found, err := w.ensureIssueAuthority(ctx, c.Issue); err != nil {
		return start, fmt.Errorf("%w: %w", supervise.ErrEngineLaunchUnavailable, err)
	} else if !found {
		return start, fmt.Errorf("%w: no verified issue mode for %s", supervise.ErrEngineLaunchUnavailable, c.Issue)
	}
	var attempt record.SessionAttempt
	var replacing bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, found, err := record.ReadEngineIssue(ctx, tx, c.Issue)
		if err != nil {
			return err
		}
		if !found || issue.Project != w.dispatchProject || issue.Status == "" || (issue.Mode != "a1" && issue.Mode != "a2") {
			return fmt.Errorf("no verified engine issue state for %s", c.Issue)
		}
		if issue.Mode == "a2" {
			if c.EngineAttemptID != "" {
				attempt, found, err = record.ReadSessionAttempt(ctx, tx, c.EngineAttemptID)
				if err != nil {
					return err
				}
				if !found || !attemptOfClaim(attempt, c) {
					return supervise.ErrStartLeft
				}
				if attempt.EndedAt != nil {
					if c.Role != claim.RoleArchitect {
						return supervise.ErrStartLeft
					}
					attempt, _, err = record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
				}
			} else {
				attempt, _, err = record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
			}
		} else if c.EngineAttemptID != "" {
			return supervise.ErrStartLeft
		}
		if err != nil {
			return err
		}
		intent, err := c.EngineLaunchIntent(engineClaimOf(w.dispatchProject, issue, attempt))
		if err != nil || intent == supervise.EngineLaunchLegacy {
			return err
		}
		if intent == supervise.EngineLaunchCreate {
			attempt, _, err = record.WantSessionAttempt(ctx, tx, record.SessionAttempt{ID: uuid.NewString(),
				Issue: c.Issue, Revision: issue.Revision, RunEpoch: issue.RunEpoch, ModeEpoch: issue.ModeEpoch,
				Role: string(c.Role), Claim: string(c.Token), IntentAt: w.clockNow()})
			if err != nil {
				return err
			}
		}
		if intent == supervise.EngineLaunchReplace {
			replacement := uuid.NewString()
			if err := record.ReplaceSessionAttempt(ctx, tx, attempt, replacement, issue.Revision, w.clockNow()); err != nil {
				return err
			}
			attempt, found, err = record.ReadSessionAttempt(ctx, tx, replacement)
			if err != nil {
				return err
			}
			if !found {
				return supervise.ErrStartLeft
			}
			replacing = true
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
		if errors.Is(err, supervise.ErrStartLeft) {
			return start, err
		}
		return start, fmt.Errorf("%w: %w", supervise.ErrEngineLaunchUnavailable, err)
	}
	if attempt.ID == "" {
		return start, nil
	}
	if replacing {
		w.wakeOutbox(attempt.Issue, record.OutboxKindEngineSessionTerminal)
	}
	start = runtime.SessionStart{Issue: attempt.Issue, Role: attempt.Role, RequestID: attempt.RequestID,
		AttemptID: attempt.ID, SessionID: attempt.SessionID, RunEpoch: attempt.RunEpoch, Mode: "a2", ModeEpoch: attempt.ModeEpoch,
		RuntimeHandle: attempt.RuntimeHandle, Architect: c.Role == claim.RoleArchitect, AgentKey: attempt.AgentKey}
	if err := w.postEngineSessionFact(ctx, attempt, record.SessionStarting, "starting"); err != nil {
		if errors.Is(err, errEngineFactEpochLeft) {
			return start, fmt.Errorf("%w: %v", supervise.ErrStartLeft, err)
		}
		return start, fmt.Errorf("%w: %w", supervise.ErrEngineLaunchUnavailable, err)
	}
	return start, nil
}

func engineClaimOf(project string, issue record.EngineIssue, attempt record.SessionAttempt) supervise.EngineClaim {
	return supervise.EngineClaim{Mode: issue.Mode, AttemptID: attempt.ID, Generation: attempt.LaunchGeneration,
		SessionID: attempt.SessionID, Receipted: attempt.ReceiptAt != nil, Open: issue.OpenForEngineSession(project),
		Current: issue.Project == project && issue.Mode == "a2" &&
			issue.RunEpoch == attempt.RunEpoch && issue.ModeEpoch == attempt.ModeEpoch}
}

func (w *workflowRuntime) recordEngineReceipt(ctx context.Context, c supervise.Claim) error {
	if c.EngineAttemptID == "" {
		if c.EngineOwned {
			return claim.SameAgentRefusal
		}
		return nil
	}
	var attempt record.SessionAttempt
	var found bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		attempt, found, err = record.ReadSessionAttempt(ctx, tx, c.EngineAttemptID)
		return err
	}); err != nil {
		return err
	}
	if !found || !attemptOfClaim(attempt, c) || attempt.EndedAt != nil || attempt.SessionID != c.Session || attempt.LaunchGeneration != c.Generation {
		return claim.SameAgentRefusal
	}
	if attempt.ReceiptAt != nil {
		return nil
	}
	if attempt.State != record.SessionStarting {
		return claim.SameAgentRefusal
	}
	if attempt.AgentKey == "" {
		attempt.AgentKey = record.FreshSessionKey(attempt.ID)
	}
	if err := w.postEngineSessionFact(ctx, attempt, record.SessionRunning, "running"); err != nil {
		if w.log != nil {
			w.log.Warn("could not record engine running receipt", "issue", attempt.Issue, "attempt", attempt.ID)
		}
		return err
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, changed, err := record.RunSessionAttempt(ctx, tx, attempt.ID, c.Generation, c.Session, w.clockNow())
		if err == nil && !changed {
			return claim.SameAgentRefusal
		}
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
	if c.EngineAttemptID == "" {
		return nil
	}
	var ended bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		attempt, found, err := record.ReadSessionAttempt(ctx, tx, c.EngineAttemptID)
		if err != nil || !found || !attemptOfClaim(attempt, c) || attempt.LaunchGeneration > c.Generation {
			return err
		}
		_, ended, err = record.FinishSessionAttempt(ctx, tx, attempt.ID, attempt.LaunchGeneration, state, cause, w.clockNow())
		return err
	}); err != nil {
		return err
	}
	if ended {
		w.wakeOutbox(c.Issue, record.OutboxKindEngineSessionTerminal)
	}
	return nil
}

func attemptOfClaim(attempt record.SessionAttempt, c supervise.Claim) bool {
	return attempt.Claim == string(c.Token) && attempt.Issue == c.Issue && attempt.Role == string(c.Role)
}

func (w *workflowRuntime) engineAttemptDone(ctx context.Context, c supervise.Claim, attemptID string) (bool, error) {
	var done bool
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		done, err = record.EngineSessionAttemptDone(ctx, tx, w.dispatchProject, string(c.Token), attemptID, c.Generation)
		return err
	})
	return done, err
}

var errEngineFactEpochLeft = errors.New("the engine fact's run or mode epoch has ended")

func (w *workflowRuntime) recordEngineTerminal(ctx context.Context, id string) error {
	var attempt record.SessionAttempt
	var obsolete bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		attempt, found, err = record.ReadSessionAttempt(ctx, tx, id)
		if err != nil {
			return err
		}
		if !found || attempt.EndedAt == nil || !claim.KeyOfProject(w.dispatchProject, attempt.Issue) {
			return fmt.Errorf("engine terminal outbox names no ended attempt %s in project %s", id, w.dispatchProject)
		}
		issue, found, err := record.ReadEngineIssue(ctx, tx, attempt.Issue)
		obsolete = found && (issue.Project != w.dispatchProject || issue.RunEpoch > attempt.RunEpoch ||
			issue.ModeEpoch > attempt.ModeEpoch || (issue.ModeEpoch == attempt.ModeEpoch && issue.Mode != "a2"))
		return err
	}); err != nil || obsolete {
		return err
	}
	err := w.postEngineSessionFact(ctx, attempt, attempt.State, attempt.Cause)
	if errors.Is(err, errEngineFactEpochLeft) {
		return nil
	}
	return err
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
		if reason == "run_epoch_stale" || reason == "mode_epoch_stale" {
			return fmt.Errorf("Dispatch did not record %s for attempt %s: %s: %w", state, attempt.ID, reason, errEngineFactEpochLeft)
		}
		return fmt.Errorf("Dispatch did not record %s for attempt %s: %s", state, attempt.ID, reason)
	}
	return nil
}
