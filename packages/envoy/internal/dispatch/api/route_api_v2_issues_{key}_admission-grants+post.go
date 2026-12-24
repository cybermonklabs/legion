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
		Method: http.MethodPost, Pattern: "/issues/{key}/admission-grants", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Resource: "admission-grants", Kind: kindComputation,
		Description: "Commit an eligible todo issue's admission at its current issue and eligibility revisions. Only the project's proven daemon can grant admission.",
		Handler:     s.postAdmissionGrant,
		Body:        requestBody{Kind: bodyJSON, Type: engineevent.EngineAdmissionGrantRequest{}},
		Shape:       routeShape{Status: http.StatusOK, Response: engineevent.EngineHTTPAnswer{}},
		Scope:       scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true,
		NoCommand: "The project daemon reserves a slot and requests its admission grant.",
	}
})

func (s *server) postAdmissionGrant(w http.ResponseWriter, r *http.Request) {
	in := v2Body[engineevent.EngineAdmissionGrantRequest](r)
	if !validWorkUUID(in.RequestID) || in.SlotReservationID == "" || in.EligibilityRevision < 0 || !validAdmissionExperiment(in.Experiment) {
		writeError(w, r, apicode.InvalidJSON, "Name a request, slot reservation, current eligibility revision and valid experiment assignment.")
		return
	}
	req := engineRequest{ID: in.RequestID, Kind: "admission_grant", RunEpoch: in.RunEpoch, ModeEpoch: in.ModeEpoch, ExpectedRevision: in.ExpectedRevision,
		PublishEngineAnswer: true, LocksWorkTree: true}
	if !s.requireWorkFactDaemon(w, r, req) {
		return
	}
	s.commitEngineRequest(w, r, r.PathValue("key"), req, nil, func(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) (engineevent.EngineHTTPAnswer, error) {
		var zero engineevent.EngineHTTPAnswer
		before, err := s.loadIssue(ctx, tx, issue.Key)
		if err != nil {
			return zero, err
		}
		if before.Status != "todo" {
			return engineAnswerRefused("status_not_todo"), nil
		}
		var eligible bool
		var revision int64
		if err := tx.QueryRow(ctx, `select coalesce((select eligible from issue_eligibility where issue_key=$1),false),
			coalesce((select eligibility_revision from issue_eligibility where issue_key=$1),0)`, issue.Key).Scan(&eligible, &revision); err != nil {
			return zero, err
		}
		if revision != in.EligibilityRevision {
			return engineAnswerRefused("revision_moved"), nil
		}
		if !eligible || !carriesLegion(before.Labels) {
			return engineAnswerRefused("not_eligible"), nil
		}
		if err := saveAdmissionExperiment(ctx, tx, issue.Key, in.Experiment); err != nil {
			return zero, err
		}
		recorded, err := bearerSessionActor(r, actor, nil)
		if err != nil {
			return zero, err
		}
		actor.Act = recorded.Act
		next, err := s.applyEngineIssueStatus(ctx, tx, before, actor, "in_progress", issueCloseCoreFact{
			requestID: req.ID, reason: "admission_grant", issue: issue,
		})
		if err != nil {
			return zero, err
		}
		return committedWorkResult(engineevent.EngineRequestAdmissionGrantResult{Revision: next})
	})
}
