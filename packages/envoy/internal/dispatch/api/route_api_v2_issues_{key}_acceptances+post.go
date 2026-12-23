package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/acceptances", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Resource: "acceptance", Kind: kindComputation,
		Description: "Accept the current pull request head of an original task as its assigned acceptor or architect.",
		Handler:     s.postWorkAcceptance, Body: requestBody{Kind: bodyJSON, Type: engineevent.EngineAcceptanceRequest{}},
		Shape: routeShape{Status: http.StatusOK, Response: engineevent.EngineHTTPAnswer{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true,
		NoCommand: "The acceptance session or architect submits its acceptance.",
	}
})

func (s *server) postWorkAcceptance(w http.ResponseWriter, r *http.Request) {
	in := v2Body[engineevent.EngineAcceptanceRequest](r)
	if !validWorkUUID(in.RequestID) || !commitid.Valid(in.AcceptedCommit) || in.TaskID == "" || in.WorkRound < 1 ||
		(in.SessionAttempt == nil) != (in.SessionRequestID == nil) ||
		in.SessionAttempt != nil && (!validWorkUUID(*in.SessionAttempt) || !validWorkUUID(*in.SessionRequestID)) {
		writeError(w, r, apicode.StatusWriteInput, "acceptance needs a task, a work round, a commit, and both session references when a session accepts")
		return
	}
	if !s.requireWorkSession(w, r) {
		return
	}
	req := engineRequest{ID: in.RequestID, Kind: "acceptance", RunEpoch: in.RunEpoch, ModeEpoch: in.ModeEpoch, ExpectedRevision: in.ExpectedRevision}
	s.commitEngineRequest(w, r, r.PathValue("key"), req, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (string, error) {
		if projectOfWorkActor(actor) != issue.Project || actor.Credential.Holds(model.ScopeLegionStatus) {
			return "writer_not_permitted", nil
		}
		if in.SessionAttempt == nil {
			return workCustodianReason(issue, actor), nil
		}
		var current bool
		err := tx.QueryRow(ctx, `select exists(select 1 from work_session_requests
			where issue_key=$1 and request_id=$2 and current_attempt=$3 and session_id=$4 and task_id=$5
			and role in ('acceptance','acceptance:owner') and state='wanted' and run_epoch=$6 and mode_epoch=$7)`,
			issue.Key, *in.SessionRequestID, *in.SessionAttempt, actor.ID, in.TaskID, issue.RunEpoch, issue.ModeEpoch).Scan(&current)
		if !current {
			return "writer_not_permitted", err
		}
		return "", err
	}, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (engineevent.EngineHTTPAnswer, error) {
		if in.SessionAttempt == nil {
			var authority *int64
			if err := tx.QueryRow(ctx, `select (to_jsonb(i)->>'architect_authority_epoch')::bigint from issues i where key=$1`, issue.Key).Scan(&authority); err != nil {
				return engineevent.EngineHTTPAnswer{}, err
			}
			if authority != nil && (in.AuthorityEpoch == nil || *in.AuthorityEpoch != *authority) {
				return engineAnswerRefused("authority_stale"), nil
			}
		}
		return s.recordWorkAcceptance(ctx, tx, issue, actor, in)
	})
}
