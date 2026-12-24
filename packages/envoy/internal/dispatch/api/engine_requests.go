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
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type engineRequest struct {
	ID, Kind                              string
	RunEpoch, ModeEpoch, ExpectedRevision int64
	AuthorityEpoch                        *int64
	MayClose                              bool
	CloseTargets                          []string
	ClosePlacement                        map[string]*closeCheckPlacement
	PublishEngineAnswer                   bool
	DeliveryBindings                      []engineevent.EngineDeliveryPullRequest
	LocksWorkTree                         bool
	WorkSourceIssues                      []string
	OverdueChild                          bool
	ObligationIDs                         []string
	DefectID                              string
}

type engineIssue struct {
	Key, Project, Mode, Custodian string
	RunEpoch, ModeEpoch, Revision int64
	Parent                        *string
	AuthorityEpoch                int64
	Descendants                   []refs.IssueDescendant
}

const engineIssueColumns = `key, project_key, mode, coalesce(case when claimed_by->>'kind' = 'session' then claimed_by->>'id' end, ''), run_epoch, mode_epoch, last_seq, parent_key, coalesce(architect_authority_epoch, 0)`

func scanEngineIssue(row pgx.Row) (engineIssue, error) {
	var issue engineIssue
	err := row.Scan(&issue.Key, &issue.Project, &issue.Mode, &issue.Custodian, &issue.RunEpoch, &issue.ModeEpoch, &issue.Revision, &issue.Parent, &issue.AuthorityEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return issue, errorf(apicode.IssueNotFound, "issue not found")
	}
	return issue, err
}

type engineCommitEventsKey struct{}
type engineCommitDeliveriesKey struct{}

type engineMessageDelivery struct {
	message model.Message
	written storedMessageWrite
}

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
	if (req.Kind == defectKind || req.Kind == defectWithdrawKind) && defectPerson(actor) {
		var permitted bool
		actor, permitted = s.actingPersonWithCredential(w, r)
		if !permitted {
			return
		}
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
	var deliveries []engineMessageDelivery
	ctx = context.WithValue(ctx, engineCommitDeliveriesKey{}, &deliveries)
	digest := sha256.Sum256(v2BodyBytes(r))
	if req.DefectID != "" {
		h := sha256.New()
		h.Write([]byte(req.DefectID))
		h.Write(v2BodyBytes(r))
		h.Sum(digest[:0])
	}
	answer, committedNow, err := s.storeEngineRequest(ctx, key, req, actor, digest[:], authorize, apply)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if committedNow {
		s.publish(ctx, pending...)
		closeWork.closes.Sweep(outlivingTheClient(r), s)
		for _, delivery := range deliveries {
			if err := s.finishStoredMessage(ctx, &delivery.message, delivery.written); err != nil {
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

func lockEngineRequestID(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('engine_request:' || lower($1), 0))`, id)
	return err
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
	if err := lockEngineRequestID(ctx, tx, req.ID); err != nil {
		return answer, false, err
	}
	owners := []store.Owner{store.IssueOwner(key)}
	for _, source := range req.WorkSourceIssues {
		owners = append(owners, store.IssueOwner(source))
	}
	var projects []string
	var descendants []refs.IssueDescendant
	if req.MayClose || req.LocksWorkTree {
		if err := lockDeploymentIssueDependencies(ctx, tx); err != nil {
			return answer, false, err
		}
		if req.MayClose {
			descendants, err = refs.IssueDescendantRows(ctx, tx, key)
			if err != nil {
				return answer, false, err
			}
			for _, child := range descendants {
				owners = append(owners, store.IssueOwner(child.Key))
				projects = append(projects, legionProjectOf(child.Key))
			}
		}
		if req.OverdueChild || len(req.ObligationIDs) != 0 {
			rows, err := tx.Query(ctx, `select distinct i.key,i.project_key from issues i where i.key in (
				select parent_key from issues where key=$1 and $2
				union select c.key from work_obligations o join issues c on c.key=o.subject_issue
					where o.addressed_issue=$1 and o.kind='overdue_child' and o.obligation_id::text=any($3)
				union select c.parent_key from work_obligations o join issues c on c.key=o.subject_issue
					where o.addressed_issue=$1 and o.kind='overdue_child' and o.obligation_id::text=any($3)
			)`, key, req.OverdueChild, req.ObligationIDs)
			if err != nil {
				return answer, false, err
			}
			var related, project string
			_, err = pgx.ForEachRow(rows, []any{&related, &project}, func() error {
				owners = append(owners, store.IssueOwner(related))
				projects = append(projects, project)
				return nil
			})
			if err != nil {
				return answer, false, err
			}
			projects = append(projects, legionProjectOf(key))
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
	isDefect := req.Kind == defectKind || req.Kind == defectWithdrawKind
	if req.Kind == "delivery_set" {
		if err := delivery.LockDeliverySet(ctx, tx, key, req.DeliveryBindings); err != nil {
			return answer, false, err
		}
	} else if isDefect {
		projects, err = lockDefectOwners(ctx, tx, key, req.DefectID)
		if err != nil {
			return answer, false, err
		}
	} else if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return answer, false, err
	}
	issue, err := scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key = $1`, key))
	if err != nil {
		return answer, false, err
	}
	issue.Descendants = descendants
	if actor.Project != nil && *actor.Project != issue.Project {
		return answer, false, errorf(apicode.IssueNotFound, "issue not found")
	}
	requester, err := engineRequestIdentity(actor)
	if err != nil {
		return answer, false, err
	}
	var sameRequester, sameRequest bool
	err = tx.QueryRow(ctx, `select coalesce(issue_key = $2 and requester = $4::jsonb,false), kind = $3 and payload_digest = $5,
		request_id::text, kind, answer, reason, current_revision, result
		from engine_requests where request_id = $1`, req.ID, key, req.Kind, requester, digest).
		Scan(&sameRequester, &sameRequest, &answer.RequestID, &answer.RequestKind, &answer.Answer, &answer.Reason, &answer.CurrentRevision, &answer.Result)
	if err == nil {
		if !sameRequester {
			return engineRequesterRefusal(req, issue, "writer_not_permitted"), false, nil
		}
		if !sameRequest {
			return engineRequesterRefusal(req, issue, "request_id_reused"), false, nil
		}
		return answer, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return answer, false, err
	}

	var reason string
	volatileHolder := req.Kind == "report" || req.Kind == "session_fact" || req.Kind == "obligation" || isDefect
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
	case issue.AuthorityEpoch != 0 && (req.Kind == "work_decision" || req.Kind == "delivery_set") &&
		!actor.Credential.Holds(model.ScopeLegionStatus) && (req.AuthorityEpoch == nil || *req.AuthorityEpoch != issue.AuthorityEpoch):
		reason = "authority_stale"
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
			if closeWork, ok := ctx.Value(engineCloseRequestKey{}).(*engineCloseRequestContext); ok {
				closeWork.closes.Discard()
			}
			if err == nil && refusedClose.issue.Key != "" {
				err = s.saveEngineCloseBasis(ctx, tx, refusedClose.issue, actor, refusedClose.basis)
			}
		} else {
			if answer.Answer == "" {
				answer.Answer = "committed"
			}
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
