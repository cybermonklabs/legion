package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/architect-authority", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Resource: "architect-authority", Kind: kindComputation,
		Description: "Record the serving architect's authority epoch and attempt. Only the issue's project daemon can write it.",
		Handler:     s.postArchitectAuthority,
		Body:        requestBody{Kind: bodyJSON, Type: engineevent.EngineArchitectAuthorityRequest{}},
		Shape:       routeShape{Status: http.StatusOK, Response: engineevent.EngineHTTPAnswer{}},
		Scope:       scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true,
		NoCommand: "The project daemon records the architect's authority.",
	}
})

func (s *server) postArchitectAuthority(w http.ResponseWriter, r *http.Request) {
	in := v2Body[engineevent.EngineArchitectAuthorityRequest](r)
	if !validWorkUUID(in.RequestID) || !validWorkUUID(in.SessionAttempt) || in.AuthorityEpoch < 1 {
		writeError(w, r, apicode.InvalidJSON, "Name the request, architect attempt and positive authority epoch.")
		return
	}
	req := engineRequest{ID: in.RequestID, Kind: "architect_authority", RunEpoch: in.RunEpoch, ModeEpoch: in.ModeEpoch, ExpectedRevision: in.ExpectedRevision}
	if !s.requireWorkFactDaemon(w, r, req) {
		return
	}
	s.commitEngineRequest(w, r, r.PathValue("key"), req, nil, func(ctx context.Context, tx pgx.Tx, issue engineIssue, _ model.Actor) (engineevent.EngineHTTPAnswer, error) {
		if issue.AuthorityEpoch >= in.AuthorityEpoch {
			return engineAnswerRefused("authority_stale"), nil
		}
		if _, err := tx.Exec(ctx, `update issues set architect_authority_epoch = $2, architect_session_attempt = $3 where key = $1`,
			issue.Key, in.AuthorityEpoch, in.SessionAttempt); err != nil {
			return engineevent.EngineHTTPAnswer{}, err
		}
		return committedWorkFactAnswer(engineevent.EngineRequestArchitectAuthorityResult{AuthorityEpoch: in.AuthorityEpoch})
	})
}
