package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type refusedCloseContextKey struct{}

type refusedEngineClose struct {
	issue engineIssue
	basis engineCloseBasis
}

func (s *server) saveEngineCloseBasis(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, basis engineCloseBasis) error {
	var revision int64
	holds := len(basis.Unmet) == 0
	err := tx.QueryRow(ctx, `insert into issue_close_basis
		(issue_key,basis_revision,work_record_revision,verification_version,holds,unmet)
		values ($1,1,$2,$3,$4,$5)
		on conflict (issue_key) do update set basis_revision=issue_close_basis.basis_revision+1,
			work_record_revision=excluded.work_record_revision, verification_version=excluded.verification_version,
			holds=excluded.holds, unmet=excluded.unmet
		returning basis_revision`, issue.Key, basis.RecordRevision, basis.VerificationVersion, holds, basis.Unmet).Scan(&revision)
	if err != nil {
		return err
	}
	payload := engineevent.IssueCloseBasisArchitect{}.Payload
	payload.Holds, payload.BasisRevision, payload.Unmet = holds, revision, basis.Unmet
	payload.WorkRecordRevision, payload.VerificationVersion = basis.RecordRevision, basis.VerificationVersion
	return s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventIssueCloseBasis, payload)
}

func (s *server) tryEngineClose(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, request, result string, revision int64, canCommit bool) (engineevent.EngineHTTPAnswer, error) {
	var zero engineevent.EngineHTTPAnswer
	if result == "verified" {
		basis, err := s.currentEngineCloseBasis(ctx, tx, issue, revision)
		if err != nil {
			return zero, err
		}
		if len(basis.Unmet) != 0 {
			if refused, ok := ctx.Value(refusedCloseContextKey{}).(*refusedEngineClose); ok {
				*refused = refusedEngineClose{issue, basis}
			}
			answer := engineAnswerRefused("close_basis_unmet")
			answer.Result, err = encodeJSON(engineevent.EngineRequestCloseBasisUnmetResult{Unmet: basis.Unmet})
			return answer, err
		}
		if !canCommit {
			return engineAnswerRefused("writer_not_permitted"), nil
		}
		if err := s.saveEngineCloseBasis(ctx, tx, issue, actor, basis); err != nil {
			return zero, err
		}
	}
	before, err := s.loadIssue(ctx, tx, issue.Key)
	if err != nil {
		return zero, err
	}
	if before.Status == "done" {
		return committedWorkResult(engineevent.EngineRequestCloseRequestResult{Revision: int64(before.LastSeq)})
	}
	if s.deps.ParentStatusRule.On() && s.deps.ParentStatusRule.holds(issue.Project) {
		plan := issueWritePlan{steps: []issueWriteStep{{
			key: issue.Key, title: before.Title, project: issue.Project,
			statusBefore: before.Status, statusAfter: new("done"), parentBefore: before.Parent,
		}}}
		conflict, err := parentStatusConflictOf(ctx, tx, plan, s.deps.ParentStatusRule.holds, projectOfWorkActor(actor))
		if err != nil {
			return zero, err
		}
		if conflict != nil {
			return zero, conflict
		}
	}
	if _, err := tx.Exec(ctx, `update issues set status='done', closed_at=clock_timestamp(),
		`+workStopEpochSQL+` where key=$1`, issue.Key); err != nil {
		return zero, err
	}
	if before.Claim != nil {
		if err := writeIssueClaim(ctx, tx, issue.Key, nil); err != nil {
			return zero, err
		}
	}
	after, err := s.loadIssue(ctx, tx, issue.Key)
	if err != nil {
		return zero, err
	}
	payload, err := buildIssueWriteEventPayload(ctx, tx, before, after, issueChangedFields(before, after))
	if err != nil {
		return zero, err
	}
	if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, "issue.closed", payload); err != nil {
		return zero, err
	}
	status := engineevent.IssueStatusChangedArchitect{}.Payload
	status.OldStatus, status.NewStatus = before.Status, "done"
	status.WriterKind, status.Writer = "architect", actor.ID
	if actor.Credential.Holds(model.ScopeLegionStatus) {
		status.WriterKind = "daemon"
	}
	status.Reason = "close"
	if result == "cancelled" {
		status.Reason = "cancelled_by_parent"
	}
	status.RequestID, status.PreviousRunEpoch = &request, before.RunEpoch
	var projection engineevent.IssueStatusChangedEngine
	projection.RunEpoch, projection.Mode, projection.ModeEpoch = after.RunEpoch, after.Mode, after.ModeEpoch
	projection.Payload.OldStatus, projection.Payload.NewStatus = status.OldStatus, status.NewStatus
	projection.Payload.WriterKind, projection.Payload.Reason = status.WriterKind, status.Reason
	projection.Payload.RequestID, projection.Payload.PreviousRunEpoch = status.RequestID, status.PreviousRunEpoch
	row := issueOwner(issue.Key).event(engineevent.EngineEventIssueStatusChanged, actor.Recorded(), status)
	row.Engine = projection
	appended, err := s.deps.Events.Append(ctx, tx, row)
	if err != nil {
		return zero, err
	}
	if before.Claim != nil {
		released, err := s.deps.Events.Append(ctx, tx, claimEvent("issue.released", issue.Key, actor, after, before.Claim, "closed", payload.Ancestors))
		if err != nil {
			return zero, err
		}
		if pending, ok := ctx.Value(engineCommitEventsKey{}).(*[]model.Event); ok {
			*pending = append(*pending, released)
		}
	}
	writer := issueWriter{actor: actor.Recorded(), credential: actor.Credential, callerProject: projectOfWorkActor(actor)}
	appendRow := func(row model.Event) (*model.Event, error) {
		event, err := s.deps.Events.Append(ctx, tx, row)
		return &event, err
	}
	children, err := s.stopWorkDescendants(ctx, tx, appendRow, writer, issue.Key, issue.Descendants)
	if err != nil {
		return zero, err
	}
	if pending, ok := ctx.Value(engineCommitEventsKey{}).(*[]model.Event); ok {
		*pending = append(*pending, appended)
		for _, child := range children {
			*pending = append(*pending, *child)
		}
	}
	return committedWorkResult(engineevent.EngineRequestCloseRequestResult{Revision: int64(appended.Seq)})
}

func (s *server) applyWorkClose(ctx context.Context, tx pgx.Tx, origin engineIssue, actor model.Actor, decision engineevent.EngineWorkDecision, raw json.RawMessage) (engineevent.EngineHTTPAnswer, error) {
	var action engineevent.EngineCloseAction
	if err := json.Unmarshal(raw, &action); err != nil || action.TargetIssue == "" || (action.Result != "verified" && action.Result != "cancelled") {
		return engineevent.EngineHTTPAnswer{}, errorf(apicode.StatusWriteInput, "close needs target_issue and result")
	}
	target, revision := origin, decision.RecordRevision-1
	if action.TargetIssue != origin.Key {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(action.TargetIssue)); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		var parent *string
		if err := tx.QueryRow(ctx, `select parent_key from issues where key=$1 for update`, action.TargetIssue).Scan(&parent); err != nil || parent == nil || *parent != origin.Key {
			return engineAnswerRefused("writer_not_permitted"), nil
		}
		var err error
		target, err = scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key=$1`, action.TargetIssue))
		if err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		if err := tx.QueryRow(ctx, `select coalesce((select record_revision from work_records where issue_key=$1),0)`, target.Key).Scan(&revision); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
	}
	target.Descendants = descendantsBelow(origin.Descendants, origin.Key, target.Key)
	if action.Result == "cancelled" && (target.Key == origin.Key || action.Reason == nil || strings.TrimSpace(*action.Reason) == "") {
		return engineAnswerRefused("writer_not_permitted"), nil
	}
	return s.tryEngineClose(ctx, tx, target, actor, decision.DecisionID, action.Result, revision, origin.Mode == "a2" || target.Key != origin.Key)
}

func (s *server) postEngineCloseRequest(w http.ResponseWriter, r *http.Request) {
	body := v2Body[engineevent.EngineCloseRequest](r)
	req := engineRequest{ID: body.RequestID, Kind: "close_request", RunEpoch: body.RunEpoch, ModeEpoch: body.ModeEpoch, ExpectedRevision: body.ExpectedRevision, MayClose: true}
	if !s.requireWorkFactDaemon(w, r, req) {
		return
	}
	s.commitEngineRequest(w, r, r.PathValue("key"), req, func(_ context.Context, _ pgx.Tx, issue engineIssue, _ model.Actor) (string, error) {
		if issue.Mode != "a1" || body.Kind != "verified" {
			return "writer_not_permitted", nil
		}
		return "", nil
	}, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (engineevent.EngineHTTPAnswer, error) {
		var revision int64
		if err := tx.QueryRow(ctx, `select coalesce((select record_revision from work_records where issue_key=$1),0)`, issue.Key).Scan(&revision); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		if revision != body.WorkRecordRevision {
			return engineAnswerRefused("record_revision_moved"), nil
		}
		return s.tryEngineClose(ctx, tx, issue, actor, body.RequestID, body.Kind, revision, true)
	})
}
