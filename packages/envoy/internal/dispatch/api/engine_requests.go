package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type engineRequest struct {
	ID, Kind                              string
	RunEpoch, ModeEpoch, ExpectedRevision int64
	MayClose                              bool
	CloseTargets                          []string
	ClosePlacement                        map[string]*closeCheckPlacement
	PublishEngineAnswer                   bool
	DeliveryBindings                      []engineevent.EngineDeliveryPullRequest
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

type engineCloseRequestKey struct{}

type engineCloseRequestContext struct {
	closes    issueCloseCoreCommit
	placement map[string]*closeCheckPlacement
}

func (s *server) appendEngineWorkEvent(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, kind string, architect, engine any) error {
	row := events.EngineWorkEvent(issueOwner(issue.Key).event(kind, actor.Recorded(), nil), architect, engine)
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
	closeWork := engineCloseRequestContext{placement: req.ClosePlacement}
	defer closeWork.closes.Discard()
	ctx = context.WithValue(ctx, engineCloseRequestKey{}, &closeWork)
	answer, committedNow, err := s.storeEngineRequest(ctx, key, req, actor, v2BodyBytes(r), authorize, apply)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if committedNow {
		s.publish(ctx, pending...)
		closeWork.closes.Sweep(outlivingTheClient(r), s)
	}
	s.maybeLoseEngineAnswer(r, string(req.Kind), committedNow)
	writeEngineAnswer(w, answer)
}

func writeEngineAnswer(w http.ResponseWriter, answer engineevent.EngineHTTPAnswer) {
	status := http.StatusOK
	if answer.Answer == "refused" {
		status = http.StatusConflict
		if answer.Reason != nil && (*answer.Reason == "not_custodian" || *answer.Reason == "writer_not_permitted") {
			status = http.StatusForbidden
		}
	}
	WriteJSON(w, status, answer)
}

func engineRequestIdentity(actor model.Actor) (json.RawMessage, error) {
	var principal string
	if actor.Credential != nil {
		principal = actor.Credential.Principal
	}
	return encodeJSON(struct {
		Actor     model.Actor `json:"actor"`
		Principal string      `json:"principal"`
	}{actor.Recorded(), principal})
}

type engineRequestLedger struct {
	id, kind, issue, repository string
	requester                   json.RawMessage
	digest                      [sha256.Size]byte
}

func beginEngineRequestLedger(ctx context.Context, tx pgx.Tx, id, kind, issue, repository string, actor model.Actor, body []byte) (engineRequestLedger, error) {
	requester, err := engineRequestIdentity(actor)
	if err != nil {
		return engineRequestLedger{}, err
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('engine_request:' || lower($1), 0))`, id); err != nil {
		return engineRequestLedger{}, err
	}
	return engineRequestLedger{id: id, kind: kind, issue: issue, repository: repository, requester: requester, digest: sha256.Sum256(body)}, nil
}

func (l engineRequestLedger) read(ctx context.Context, tx pgx.Tx, revision int64) (engineevent.EngineHTTPAnswer, bool, error) {
	answer := engineevent.EngineHTTPAnswer{RequestID: l.id, RequestKind: l.kind}
	var sameRequester, sameRequest bool
	err := tx.QueryRow(ctx, `select same_requester, same_request, answer, reason, current_revision,
		case when same_requester and same_request then result end
		from (select requester = $2::jsonb as same_requester,
			issue_key is not distinct from nullif($3,'') and repository is not distinct from nullif($4,'')
				and kind = $5 and payload_digest = $6 as same_request,
			answer, reason, current_revision, result
			from engine_requests where request_id = $1) recorded`,
		l.id, l.requester, l.issue, l.repository, l.kind, l.digest[:]).
		Scan(&sameRequester, &sameRequest, &answer.Answer, &answer.Reason, &answer.CurrentRevision, &answer.Result)
	if errors.Is(err, pgx.ErrNoRows) {
		return engineevent.EngineHTTPAnswer{}, false, nil
	}
	if err != nil {
		return engineevent.EngineHTTPAnswer{}, false, err
	}
	if !sameRequester {
		return engineRequesterRefusal(engineRequest{ID: l.id, Kind: l.kind}, engineIssue{Revision: revision}, "writer_not_permitted"), true, nil
	}
	if !sameRequest {
		return engineRequesterRefusal(engineRequest{ID: l.id, Kind: l.kind}, engineIssue{Revision: revision}, "request_id_reused"), true, nil
	}
	return answer, true, nil
}

func (l engineRequestLedger) record(ctx context.Context, tx pgx.Tx, answer *engineevent.EngineHTTPAnswer) error {
	answer.RequestID, answer.RequestKind = l.id, l.kind
	if len(answer.Result) == 0 {
		answer.Result = json.RawMessage("null")
	}
	return tx.QueryRow(ctx, `insert into engine_requests
		(request_id, issue_key, repository, kind, requester, payload_digest, answer, reason, current_revision, result)
		values ($1,nullif($2,''),nullif($3,''),$4,$5,$6,$7,$8,$9,$10) returning result`,
		l.id, l.issue, l.repository, l.kind, l.requester, l.digest[:],
		answer.Answer, answer.Reason, answer.CurrentRevision, answer.Result).Scan(&answer.Result)
}

func (s *server) storeEngineRequest(
	ctx context.Context, key string, req engineRequest, actor model.Actor, body []byte,
	authorize func(context.Context, pgx.Tx, engineIssue, model.Actor) (string, error),
	apply func(context.Context, pgx.Tx, engineIssue, model.Actor) (engineevent.EngineHTTPAnswer, error),
) (engineevent.EngineHTTPAnswer, bool, error) {
	var answer engineevent.EngineHTTPAnswer
	tx, err := s.begin(ctx)
	if err != nil {
		return answer, false, err
	}
	defer tx.Rollback(ctx)
	ledger, err := beginEngineRequestLedger(ctx, tx, req.ID, req.Kind, key, "", actor, body)
	if err != nil {
		return answer, false, err
	}
	owners := []store.Owner{store.IssueOwner(key)}
	var projects []string
	if req.MayClose {
		if err := lockDeploymentIssueDependencies(ctx, tx); err != nil {
			return answer, false, err
		}
		var closeParents []string
		rows, err := tx.Query(ctx, `select key,project_key,parent_key from issues
			where (key=$2 or key=any($1)) and (key=$2 or parent_key=$2)`, req.CloseTargets, key)
		if err != nil {
			return answer, false, err
		}
		for rows.Next() {
			var target, project string
			var parent *string
			if err := rows.Scan(&target, &project, &parent); err != nil {
				rows.Close()
				return answer, false, err
			}
			owners = append(owners, store.IssueOwner(target))
			if parent != nil {
				owners = append(owners, store.IssueOwner(*parent))
				closeParents = append(closeParents, *parent)
			}
			projects = append(projects, project)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return answer, false, err
		}
		if s.deps.ParentStatusRule.On() {
			for _, parent := range closeParents {
				chain, err := readRuleChain(ctx, tx, parent)
				if err != nil {
					return answer, false, err
				}
				for _, row := range chain {
					if s.deps.ParentStatusRule.holds(row.project) {
						owners = append(owners, store.IssueOwner(row.key))
						projects = append(projects, row.project)
					}
				}
			}
		}
	}
	if req.Kind == "delivery_set" {
		if err := delivery.LockDeliverySet(ctx, tx, key, req.DeliveryBindings); err != nil {
			return answer, false, err
		}
	} else if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return answer, false, err
	}
	issue, err := scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key = $1`, key))
	if err != nil {
		return answer, false, err
	}
	if actor.Project != nil && *actor.Project != issue.Project {
		return answer, false, errorf(apicode.IssueNotFound, "issue not found")
	}
	if previous, found, err := ledger.read(ctx, tx, issue.Revision); err != nil || found {
		return previous, false, err
	}

	var reason string
	volatileHolder := req.Kind == "report" || req.Kind == "session_fact" || req.Kind == "obligation"
	if volatileHolder && authorize != nil {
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
	case req.Kind != "report" && req.ModeEpoch != issue.ModeEpoch:
		reason = "mode_epoch_stale"
	case engineRequestFencesIssueRevision(req.Kind) && req.ExpectedRevision != issue.Revision:
		reason = "revision_moved"
	}
	if reason == "" && !volatileHolder && authorize != nil {
		reason, err = authorize(ctx, tx, issue, actor)
		if err != nil {
			return answer, false, err
		}
	}
	if reason != "" {
		answer = engineAnswerRefused(reason)
	} else {
		if err := events.LockEngineProjects(ctx, tx, projects); err != nil {
			return answer, false, err
		}
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return answer, false, err
		}
		defer attempt.Rollback(ctx)
		var actions []model.Event
		applyCtx := context.WithValue(ctx, engineCommitEventsKey{}, &actions)
		var refusedClose string
		applyCtx = context.WithValue(applyCtx, refusedCloseContextKey{}, &refusedClose)
		answer, err = apply(applyCtx, attempt, issue, actor)
		if err != nil {
			return answer, false, err
		}
		if answer.Answer == "refused" {
			err = attempt.Rollback(ctx)
			if closeWork, ok := ctx.Value(engineCloseRequestKey{}).(*engineCloseRequestContext); ok {
				closeWork.closes.Discard()
			}
			if err == nil && refusedClose != "" {
				err = s.saveRefusedEngineCloseBasis(ctx, tx, refusedClose, actor)
			}
		} else {
			answer.Answer = "committed"
			err = attempt.Commit(ctx)
			if pending, ok := ctx.Value(engineCommitEventsKey{}).(*[]model.Event); ok {
				*pending = append(*pending, actions...)
			}
		}
		if err != nil {
			return answer, false, err
		}
	}
	if err := tx.QueryRow(ctx, `select last_seq + 1 from issues where key = $1`, key).Scan(&answer.CurrentRevision); err != nil {
		return answer, false, err
	}
	if err := ledger.record(ctx, tx, &answer); err != nil {
		return answer, false, err
	}
	var engine any
	if req.PublishEngineAnswer && (answer.Reason == nil || *answer.Reason != "close_basis_unmet") {
		engine = engineevent.RequestAnsweredEngine{Payload: answer, RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	}
	architect := engineevent.RequestAnsweredArchitect{Payload: answer, RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventRequestAnswered, architect, engine); err != nil {
		return answer, false, err
	}
	closeWork, _ := ctx.Value(engineCloseRequestKey{}).(*engineCloseRequestContext)
	if closeWork == nil {
		err = tx.Commit(ctx)
	} else {
		err = closeWork.closes.Commit(ctx, tx)
	}
	if err != nil {
		return answer, false, err
	}
	return answer, true, nil
}

func engineRequestFencesIssueRevision(kind string) bool {
	switch kind {
	case "architect_authority", "admission_grant":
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
