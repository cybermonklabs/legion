package daemon

import (
	"context"
	"encoding/json"
	"fmt"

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

func (w *workflowRuntime) attachEngineSessionHooks(deps *supervise.Deps) {
	deps.CheckEngineLaunch = w.checkEngineLaunch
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
		attempt, found, err := record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
		if err != nil || !found || attempt.State != record.SessionStarting || attempt.ReceiptAt != nil ||
			attempt.Issue != c.Issue || attempt.Role != string(c.Role) || attempt.LaunchGeneration != c.Generation ||
			attempt.SessionID == "" || (c.Session != "" && attempt.SessionID != c.Session) {
			return err
		}
		issue, found, err := record.ReadEngineIssue(ctx, tx, c.Issue)
		if err != nil || !found || !issue.CurrentForEngineSession(w.dispatchProject, attempt.RunEpoch, attempt.ModeEpoch) {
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
	var attempt record.SessionAttempt
	var replacementRevision int64
	var replacing bool
	var factID string
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if !w.engineProjectionReady() {
			return checkClaimWithoutEngineProjection(ctx, tx, c)
		}
		issue, found, err := record.ReadEngineIssue(ctx, tx, c.Issue)
		if err != nil {
			return err
		}
		if !found {
			known, err := record.EngineAttemptIdentifiesClaim(ctx, tx, string(c.Token), c.Session, c.Generation)
			if known {
				return supervise.ErrStartLeft
			}
			return err
		}
		if issue.Status == "" {
			return supervise.ErrStartLeft
		}
		if issue.Mode == "a1" {
			current, err := engineProjectedClaimRunCurrent(ctx, tx, c, issue)
			if err != nil {
				return err
			}
			if !current {
				return supervise.ErrStartLeft
			}
			runEpoch := issue.RunEpoch
			if issue.Status == record.DoneStatus {
				runEpoch--
			}
			start = runtime.SessionStart{Issue: c.Issue, Role: string(c.Role), Mode: "a1",
				RunEpoch: runEpoch, ModeEpoch: issue.ModeEpoch, Architect: c.Role == claim.RoleArchitect}
			return nil
		}
		if !issue.OpenForEngineSession(w.dispatchProject) {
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
			factID, err = record.QueueEngineSessionFact(ctx, tx, w.records, attempt, record.SessionFailed, "process_lost", replacementRevision, w.clockNow(), "")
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
		factID, err = record.QueueEngineSessionFact(ctx, tx, w.records, attempt, record.SessionStarting, "starting", issue.Revision, w.clockNow(), "")
		return err
	}); err != nil {
		return start, err
	}
	if attempt.ID == "" {
		return start, nil
	}
	if replacing {
		if err := w.requireEngineFact(ctx, factID); err != nil {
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
	if err := w.requireEngineFact(ctx, factID); err != nil {
		return start, err
	}
	if c.Role == claim.RoleArchitect {
		if err := w.pinArchitectAuthority(ctx, &attempt); err != nil {
			return start, err
		}
	}
	return runtime.SessionStart{Issue: attempt.Issue, Role: attempt.Role, RequestID: attempt.RequestID,
		AttemptID: attempt.ID, SessionID: attempt.SessionID, RunEpoch: attempt.RunEpoch, Mode: "a2", ModeEpoch: attempt.ModeEpoch,
		RuntimeHandle: attempt.RuntimeHandle, Architect: c.Role == claim.RoleArchitect, AgentKey: attempt.AgentKey,
		AuthorityEpoch: attempt.AuthorityEpoch}, nil
}

func (w *workflowRuntime) pinArchitectAuthority(ctx context.Context, attempt *record.SessionAttempt) error {
	if attempt.AuthorityEpoch == 0 {
		issue, err := w.dispatch.IssueRow(ctx, attempt.Issue)
		if err != nil {
			return err
		}
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			attempt.AuthorityEpoch, err = record.QueueArchitectAuthority(ctx, tx, w.records, *attempt, issue.LastSeq, w.clockNow())
			return err
		}); err != nil {
			return err
		}
	}
	answer, err := w.awaitEngineRequest(ctx, record.ArchitectAuthorityRequestID(attempt.ID))
	if err != nil {
		return err
	}
	var granted engineevent.EngineRequestArchitectAuthorityResult
	if err := json.Unmarshal(answer.Result, &granted); err != nil || granted.AuthorityEpoch != attempt.AuthorityEpoch {
		return fmt.Errorf("Dispatch did not confirm authority epoch %d of architect attempt %s", attempt.AuthorityEpoch, attempt.ID)
	}
	return nil
}

func (w *workflowRuntime) recordEngineReceipt(ctx context.Context, c supervise.Claim) error {
	if c.Issue == "" || c.Role == claim.RoleController {
		return nil
	}
	var attempt record.SessionAttempt
	var factID string
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		current, err := w.engineClaimRunCurrent(ctx, tx, c)
		if err != nil {
			return err
		}
		if !current {
			if enginefault.SkipReceiptEpoch() {
				return nil
			}
			return claim.SameAgentRefusal
		}
		var found bool
		attempt, found, err = record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
		if err != nil {
			return err
		}
		if !found || attempt.State != record.SessionStarting {
			ended, err := record.EngineLaunchWasRetired(ctx, tx, string(c.Token), c.Session, c.Generation)
			if err != nil {
				return err
			}
			if ended {
				return claim.SameAgentRefusal
			}
			return nil
		}
		if attempt.SessionID != c.Session || attempt.LaunchGeneration != c.Generation {
			return claim.SameAgentRefusal
		}
		issue, found, err := record.ReadEngineIssue(ctx, tx, attempt.Issue)
		if err != nil {
			return err
		}
		if !found || issue.RunEpoch != attempt.RunEpoch || issue.ModeEpoch != attempt.ModeEpoch {
			return claim.SameAgentRefusal
		}
		if attempt.AgentKey == "" {
			attempt.AgentKey = record.FreshSessionKey(attempt.ID)
		}
		factID, err = record.QueueEngineSessionFact(ctx, tx, w.records, attempt, record.SessionRunning, "running", issue.Revision, w.clockNow(), "")
		return err
	}); err != nil || factID == "" {
		return err
	}
	if err := w.requireEngineFact(ctx, factID); err != nil {
		return err
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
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
	var queued bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		attempt, found, err := record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
		if err != nil || !found {
			return err
		}
		if attempt.LaunchGeneration != c.Generation || (c.Session != "" && c.Session != attempt.SessionID) {
			return nil
		}
		issue, found, err := record.ReadEngineIssue(ctx, tx, attempt.Issue)
		if err != nil {
			return err
		}
		revision := attempt.Revision
		if found {
			revision = issue.Revision
		}
		now := w.clockNow()
		_, ended, err := record.FinishSessionAttempt(ctx, tx, attempt.ID, attempt.LaunchGeneration, state, cause, now)
		if err != nil || !ended {
			return err
		}
		_, err = record.QueueEngineSessionFact(ctx, tx, w.records, attempt, state, cause, revision, now, "")
		queued = err == nil
		return err
	}); err != nil {
		return err
	}
	if queued {
		w.outbox.wake(c.Issue, record.OutboxKindEngineRequest)
	}
	return nil
}

func (w *workflowRuntime) requireEngineFact(ctx context.Context, id string) error {
	_, err := w.awaitEngineRequest(ctx, id)
	return err
}

func (w *workflowRuntime) awaitEngineRequest(ctx context.Context, id string) (engineevent.EngineHTTPAnswer, error) {
	request, found, err := record.ReadEngineRequest(ctx, w.pool, id)
	if err != nil {
		return engineevent.EngineHTTPAnswer{}, err
	}
	if !found {
		return engineevent.EngineHTTPAnswer{}, fmt.Errorf("engine request %s was not queued", id)
	}
	if request.State == "owed" {
		row := record.OutboxRow{ID: request.OutboxID, Issue: request.Issue, Kind: record.OutboxKindEngineRequest}
		if err := w.outbox.runRow(ctx, row); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		w.outbox.wake(request.Issue, row.Kind)
		request, found, err = record.ReadEngineRequest(ctx, w.pool, id)
		if err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
	}
	if found && request.State == "committed" {
		return request.Answer, nil
	}
	reason := request.State
	if request.Answer.Reason != nil {
		reason = *request.Answer.Reason
	}
	return engineevent.EngineHTTPAnswer{}, fmt.Errorf("Dispatch has not committed engine request %s: %s", id, reason)
}
