package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type engineRequest struct {
	ID, Kind                              string
	RunEpoch, ModeEpoch, ExpectedRevision int64
	MayClose                              bool
	LocksWorkTree                         bool
	ReauthorizeReplay                     bool
}

type engineIssue struct {
	Key, Project, Mode, Custodian string
	RunEpoch, ModeEpoch, Revision int64
}

const engineIssueColumns = `key, project_key, mode, coalesce(case when claimed_by->>'kind' = 'session' then claimed_by->>'id' end, ''), run_epoch, mode_epoch, last_seq`

func scanEngineIssue(row pgx.Row) (engineIssue, error) {
	var issue engineIssue
	err := row.Scan(&issue.Key, &issue.Project, &issue.Mode, &issue.Custodian, &issue.RunEpoch, &issue.ModeEpoch, &issue.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return issue, errorf(apicode.IssueNotFound, "issue not found")
	}
	return issue, err
}

type engineCommitEventsKey struct{}
type engineCommitDeliveriesKey struct{}

type engineMessageDelivery struct {
	message model.Message
	mode    string
}

func (s *server) appendEngineWorkEvent(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, kind string, payload any) error {
	row, err := events.EngineWorkEvent(issueOwner(issue.Key).event(kind, actor.Recorded(), payload), issue.RunEpoch, issue.Mode, issue.ModeEpoch)
	if err != nil {
		return err
	}
	event, err := s.appendEvent(ctx, tx, row)
	if err == nil {
		if pending, ok := ctx.Value(engineCommitEventsKey{}).(*[]model.Event); ok {
			*pending = append(*pending, event)
		}
	}
	return err
}

func engineAnswerRefused(reason string) engineevent.EngineHTTPAnswer {
	return engineevent.EngineHTTPAnswer{Answer: "refused", Reason: &reason}
}

func (s *server) commitEngineRequest(
	w http.ResponseWriter, r *http.Request, key string, req engineRequest,
	authorize func(context.Context, pgx.Tx, engineIssue, model.Actor) (string, error),
	apply func(context.Context, pgx.Tx, engineIssue, model.Actor) (engineevent.EngineHTTPAnswer, error),
) {
	id, err := uuid.Parse(req.ID)
	if err != nil || id == uuid.Nil {
		writeError(w, r, apicode.StatusWriteInput, "request_id must be a UUID")
		return
	}
	req.ID = id.String()
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !actor.Proven || actor.ID == "" {
		writeError(w, r, apicode.StatusWriteNotPermitted, "this request needs an authenticated requester")
		return
	}
	var pending []model.Event
	ctx := context.WithValue(r.Context(), engineCommitEventsKey{}, &pending)
	var deliveries []engineMessageDelivery
	ctx = context.WithValue(ctx, engineCommitDeliveriesKey{}, &deliveries)
	digest := sha256.Sum256(v2BodyBytes(r))
	answer, committedNow, err := s.storeEngineRequest(ctx, key, req, actor, digest[:], authorize, apply)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if committedNow {
		s.publish(ctx, pending...)
		for _, delivery := range deliveries {
			if err := s.sendHeldMessageOn(ctx, delivery.message, delivery.mode); err != nil {
				slog.Warn("dispatch: send committed work message", "message", delivery.message.ID, "error", err)
			}
		}
	}
	s.maybeLoseEngineAnswer(r, string(req.Kind), committedNow)
	status := http.StatusOK
	if answer.Answer == "refused" {
		status = http.StatusConflict
		if answer.Reason != nil && (*answer.Reason == "not_custodian" || *answer.Reason == "writer_not_permitted") {
			status = http.StatusForbidden
		}
	}
	WriteJSON(w, status, answer)
}

func (s *server) storeEngineRequest(
	ctx context.Context, key string, req engineRequest, actor model.Actor, digest []byte,
	authorize func(context.Context, pgx.Tx, engineIssue, model.Actor) (string, error),
	apply func(context.Context, pgx.Tx, engineIssue, model.Actor) (engineevent.EngineHTTPAnswer, error),
) (engineevent.EngineHTTPAnswer, bool, error) {
	var answer engineevent.EngineHTTPAnswer
	tx, err := s.begin(ctx)
	if err != nil {
		return answer, false, err
	}
	defer tx.Rollback(ctx)
	// A request ID is global: writers of different issues must check the same ledger entry in order.
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('engine_request:' || $1, 0))`, req.ID); err != nil {
		return answer, false, err
	}
	if req.LocksWorkTree || req.MayClose && s.deps.ParentStatusRule.On() {
		if err := lockDeploymentIssueDependencies(ctx, tx); err != nil {
			return answer, false, err
		}
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
		return answer, false, err
	}
	issue, err := scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key = $1 for update`, key))
	if err != nil {
		return answer, false, err
	}
	if actor.Project != nil && *actor.Project != issue.Project {
		return answer, false, errorf(apicode.IssueNotFound, "issue not found")
	}
	// Store the authenticated identity, not a writer named by the request body or a token instance.
	var principal string
	if actor.Credential != nil {
		principal = actor.Credential.Principal
	}
	requester, err := encodeJSON(struct {
		Actor     model.Actor `json:"actor"`
		Principal string      `json:"principal"`
	}{actor.Recorded(), principal})
	if err != nil {
		return answer, false, err
	}
	var matches bool
	err = tx.QueryRow(ctx, `select issue_key = $2 and kind = $3 and requester = $4::jsonb and payload_digest = $5,
		request_id::text, kind, answer, reason, current_revision, result
		from engine_requests where request_id = $1`, req.ID, key, req.Kind, requester, digest).
		Scan(&matches, &answer.RequestID, &answer.RequestKind, &answer.Answer, &answer.Reason, &answer.CurrentRevision, &answer.Result)
	if err == nil {
		if matches {
			if req.ReauthorizeReplay && authorize != nil {
				reason, err := authorize(ctx, tx, issue, actor)
				if err != nil {
					return answer, false, err
				}
				if reason != "" {
					return engineRequesterRefusal(req, issue, reason), false, nil
				}
			}
			return answer, false, nil
		}
		return engineRequesterRefusal(req, issue, "writer_not_permitted"), false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return answer, false, err
	}

	var reason string
	if authorize != nil {
		reason, err = authorize(ctx, tx, issue, actor)
		if err != nil {
			return answer, false, err
		}
		if reason != "" {
			return engineRequesterRefusal(req, issue, reason), false, nil
		}
	}
	switch {
	case req.RunEpoch != issue.RunEpoch:
		reason = "run_epoch_stale"
	// Reports prove the current attempt and its effective mode under the same lock.
	case req.Kind != "report" && req.ModeEpoch != issue.ModeEpoch:
		reason = "mode_epoch_stale"
	case engineRequestFencesIssueRevision(req.Kind) && req.ExpectedRevision != issue.Revision:
		reason = "revision_moved"
	}
	if reason != "" {
		answer = engineAnswerRefused(reason)
	} else {
		// A refusal is durable, but no writes made while evaluating its actions may survive it.
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return answer, false, err
		}
		defer attempt.Rollback(ctx)
		var actions []model.Event
		applyCtx := context.WithValue(ctx, engineCommitEventsKey{}, &actions)
		var deliveries []engineMessageDelivery
		applyCtx = context.WithValue(applyCtx, engineCommitDeliveriesKey{}, &deliveries)
		var refusedClose refusedEngineClose
		applyCtx = context.WithValue(applyCtx, refusedCloseContextKey{}, &refusedClose)
		answer, err = apply(applyCtx, attempt, issue, actor)
		if err != nil {
			return answer, false, err
		}
		if answer.Answer == "refused" {
			err = attempt.Rollback(ctx)
			if err == nil && refusedClose.issue.Key != "" {
				err = s.saveEngineCloseBasis(ctx, tx, refusedClose.issue, actor, refusedClose.basis)
			}
		} else {
			answer.Answer = "committed"
			err = attempt.Commit(ctx)
			if pending, ok := ctx.Value(engineCommitEventsKey{}).(*[]model.Event); ok {
				*pending = append(*pending, actions...)
			}
			if pending, ok := ctx.Value(engineCommitDeliveriesKey{}).(*[]engineMessageDelivery); ok {
				*pending = append(*pending, deliveries...)
			}
		}
		if err != nil {
			return answer, false, err
		}
	}
	answer.RequestID, answer.RequestKind = req.ID, req.Kind
	// request.answered is the last event this transaction appends to the locked issue.
	if err := tx.QueryRow(ctx, `select last_seq + 1 from issues where key = $1`, key).Scan(&answer.CurrentRevision); err != nil {
		return answer, false, err
	}
	if len(answer.Result) == 0 {
		answer.Result = json.RawMessage("null")
	}
	if err := tx.QueryRow(ctx, `insert into engine_requests
		(request_id, issue_key, kind, requester, payload_digest, answer, reason, current_revision, result)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9) returning result`, req.ID, key, req.Kind, requester, digest,
		answer.Answer, answer.Reason, answer.CurrentRevision, answer.Result).Scan(&answer.Result); err != nil {
		return answer, false, err
	}
	if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventRequestAnswered, answer); err != nil {
		return answer, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return answer, false, err
	}
	return answer, true, nil
}

func engineRequestFencesIssueRevision(kind string) bool {
	switch kind {
	case "architect_authority", "admission_grant", "close_request":
		return true
	default:
		return false
	}
}

func engineRequesterRefusal(req engineRequest, issue engineIssue, reason string) engineevent.EngineHTTPAnswer {
	answer := engineAnswerRefused(reason)
	answer.RequestID, answer.RequestKind, answer.CurrentRevision = req.ID, req.Kind, issue.Revision
	answer.Result = json.RawMessage("null")
	return answer
}
