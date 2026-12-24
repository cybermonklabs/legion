package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type refusedCloseContextKey struct{}

func (s *server) saveRefusedEngineCloseBasis(ctx context.Context, tx pgx.Tx, key string, actor model.Actor) error {
	issue, err := scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key=$1`, key))
	if err != nil {
		return err
	}
	revision, err := closeWorkRecordRevision(ctx, tx, key)
	if err != nil {
		return err
	}
	basis, err := s.currentEngineCloseBasis(ctx, tx, issue, revision)
	if err != nil {
		return err
	}
	return s.persistEngineCloseBasis(ctx, tx, issue, actor, basis, true)
}

func closeWorkRecordRevision(ctx context.Context, tx pgx.Tx, key string) (int64, error) {
	var revision int64
	err := tx.QueryRow(ctx, `select coalesce((select record_revision from work_records where issue_key=$1),0)`, key).Scan(&revision)
	return revision, err
}

func (s *server) persistEngineCloseBasis(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, basis engineCloseBasis, force bool) error {
	var revision int64
	holds := len(basis.Unmet) == 0
	err := tx.QueryRow(ctx, `insert into issue_close_basis
		(issue_key,basis_revision,work_record_revision,verification_version,holds,unmet)
		values ($1,1,$2,$3,$4,$5)
		on conflict (issue_key) do update set basis_revision=issue_close_basis.basis_revision+1,
			work_record_revision=excluded.work_record_revision, verification_version=excluded.verification_version,
			holds=excluded.holds, unmet=excluded.unmet
		where $6 or (issue_close_basis.work_record_revision, issue_close_basis.verification_version, issue_close_basis.holds, issue_close_basis.unmet)
		    is distinct from (excluded.work_record_revision, excluded.verification_version, excluded.holds, excluded.unmet)
		returning basis_revision`, issue.Key, basis.RecordRevision, basis.VerificationVersion, holds, basis.Unmet, force).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	architect := engineevent.IssueCloseBasisArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	payload := &architect.Payload
	payload.Holds, payload.BasisRevision, payload.Unmet = holds, revision, basis.Unmet
	payload.WorkRecordRevision, payload.VerificationVersion = basis.RecordRevision, basis.VerificationVersion
	projected := engineevent.IssueCloseBasisEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	projected.Payload.Holds, projected.Payload.BasisRevision, projected.Payload.VerificationVersion = holds, revision, basis.VerificationVersion
	return s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventIssueCloseBasis, architect, projected)
}

func (s *server) tryEngineClose(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, request, result string, revision int64, canCommit bool) (engineevent.EngineHTTPAnswer, error) {
	var zero engineevent.EngineHTTPAnswer
	closeWork := ctx.Value(engineCloseRequestKey{}).(*engineCloseRequestContext)
	fact := issueCloseCoreFact{requestID: request, reason: "close", issue: issue}
	before, err := s.loadIssue(ctx, tx, issue.Key)
	if err != nil {
		return zero, err
	}
	if before.Status == "done" {
		return committedWorkResult(engineevent.EngineRequestCloseRequestResult{Revision: int64(before.LastSeq)})
	}
	children, err := s.engineOpenChildren(ctx, tx, issue)
	if err != nil {
		return zero, err
	}
	if result == "verified" || len(children) != 0 {
		basis, err := s.engineCloseBasisForChildren(ctx, tx, issue, revision, closeWork.placement[issue.Key], children)
		if err != nil {
			return zero, err
		}
		var unmet []engineevent.EngineCloseCondition
		if result == "verified" {
			for _, item := range basis.Unmet {
				if item.Condition != "open_child" {
					unmet = append(unmet, item)
				}
			}
			fact.basis = &basis
		}
		unmet = append(unmet, openChildItems(children, func(child parentStatusConflictIssue) bool {
			return seesAnswerProject(ctx, projectOfWorkActor(actor), child.project, child.private)
		})...)
		if len(unmet) != 0 {
			if refused, ok := ctx.Value(refusedCloseContextKey{}).(*string); ok {
				*refused = issue.Key
			}
			answer := engineAnswerRefused("close_basis_unmet")
			answer.Result, err = encodeJSON(engineevent.EngineRequestCloseBasisUnmetResult{Unmet: unmet})
			return answer, err
		}
	}
	if !canCommit {
		return engineAnswerRefused("writer_not_permitted"), nil
	}
	if result == "cancelled" {
		fact.reason = "cancelled_by_parent"
	}
	sequence, appended, err := s.applyEngineIssueClose(ctx, tx, &closeWork.closes, before, actor, fact)
	if err != nil {
		return zero, err
	}
	if pending, ok := ctx.Value(engineCommitEventsKey{}).(*[]model.Event); ok {
		*pending = append(*pending, appended...)
	}
	return committedWorkResult(engineevent.EngineRequestCloseRequestResult{Revision: sequence})
}

func (s *server) applyWorkClose(ctx context.Context, tx pgx.Tx, origin engineIssue, actor model.Actor, decision engineevent.EngineWorkDecision, raw json.RawMessage) (engineevent.EngineHTTPAnswer, error) {
	var action engineevent.EngineCloseAction
	if err := json.Unmarshal(raw, &action); err != nil || action.TargetIssue == "" || (action.Result != "verified" && action.Result != "cancelled") {
		return engineevent.EngineHTTPAnswer{}, errorf(apicode.StatusWriteInput, "close needs target_issue and result")
	}
	target, revision := origin, decision.RecordRevision-1
	if action.TargetIssue != origin.Key {
		child, visible, err := workCloseChild(ctx, tx, origin.Key, action.TargetIssue, actor)
		if err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		if caller := projectOfWorkActor(actor); !visible && caller != "" {
			return engineevent.EngineHTTPAnswer{}, outsideProjectScopeError(caller)
		}
		if !child || !visible {
			return engineAnswerRefused("writer_not_permitted"), nil
		}
		target, err = scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key=$1`, action.TargetIssue))
		if err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		if revision, err = closeWorkRecordRevision(ctx, tx, target.Key); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
	}
	if action.Result == "cancelled" && (target.Key == origin.Key || action.Reason == nil || strings.TrimSpace(*action.Reason) == "") {
		return engineAnswerRefused("writer_not_permitted"), nil
	}
	return s.tryEngineClose(ctx, tx, target, actor, decision.DecisionID, action.Result, revision, origin.Mode == "a2" || target.Key != origin.Key)
}

func workCloseChild(ctx context.Context, q queryer, origin, target string, actor model.Actor) (child, visible bool, err error) {
	var parent *string
	var project string
	var private bool
	err = q.QueryRow(ctx, `select i.parent_key, i.project_key, p.visibility='private'
		from issues i join projects p on p.key=i.project_key where i.key=$1`, target).Scan(&parent, &project, &private)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	child = parent != nil && *parent == origin
	if caller := projectOfWorkActor(actor); caller != "" {
		return child, seesAnswerProject(ctx, caller, project, private), nil
	}
	if !child {
		return false, false, nil
	}
	viewer, err := access.Resolve(ctx, q, actor)
	return true, err == nil && viewerReads(viewer, project), err
}

func (s *server) preloadWorkDecisionCloses(r *http.Request, request engineevent.EngineWorkDecisionRequest, targets []string, verify map[string]bool) (map[string]*closeCheckPlacement, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	ctx := r.Context()
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return nil, err
	}
	pool := s.deps.Store.Pool
	origin := r.PathValue("key")
	var allowed bool
	err = pool.QueryRow(ctx, `select exists (
		select 1 from issues i where i.key=$1 and i.claimed_by->>'kind'='session' and i.claimed_by->>'id'=$2
		and i.run_epoch=$4 and i.mode_epoch=$5
	) and not exists (select 1 from engine_requests where request_id=$3)`, origin, actor.ID, request.RequestID, request.RunEpoch, request.ModeEpoch).Scan(&allowed)
	if err != nil || !allowed {
		return nil, err
	}
	placements := make(map[string]*closeCheckPlacement, len(targets))
	var settled []string
	for _, target := range targets {
		if _, seen := placements[target]; seen {
			continue
		}
		if target == origin && !verify[target] {
			continue
		}
		if target != origin {
			child, visible, err := workCloseChild(ctx, pool, origin, target, actor)
			if err != nil {
				return nil, err
			}
			if !child || !visible {
				continue
			}
		}
		s.settleIssueBeforeClose(outlivingTheClient(r), target)
		placements[target] = nil
		settled = append(settled, target)
	}
	for _, target := range settled {
		if !verify[target] {
			continue
		}
		placement, err := s.preloadEngineCloseChecks(ctx, target)
		if err != nil {
			return nil, err
		}
		placements[target] = placement
	}
	return placements, nil
}
