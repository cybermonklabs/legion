package api

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ForceStartRequest names an existing Dispatch authorization, never a local grant.
type ForceStartRequest struct {
	RequestID string `json:"request_id"`
}

func (s *server) forceStartRoute(w http.ResponseWriter, r *http.Request) {
	var request ForceStartRequest
	if !s.readBody(w, r, &request, nil) {
		return
	}
	key := r.PathValue("key")
	if _, err := uuid.Parse(request.RequestID); err != nil || !claim.KeyOfProject(s.dispatchProject, key) {
		s.writeFailure(w, r, http.StatusBadRequest, "FORCE_START_REQUEST_INVALID", "name an existing Dispatch request uuid and an issue of this daemon's project")
		return
	}
	if s.pool == nil || len(s.handlers) == 0 {
		s.writeFailure(w, r, http.StatusConflict, "FORCE_START_UNAVAILABLE", "this daemon runs no admission workflow")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.stateBound)
	fact, err := intake.PrepareForceStart(ctx, s.pool, s.records, s.dispatch, s.dispatchProject, intake.ForceStart{Issue: key, RequestID: request.RequestID})
	cancel()
	if err != nil {
		s.logRequestFailure(r, err, "api: prepare the authorized Force start request")
		s.writeFailure(w, r, http.StatusServiceUnavailable, "FORCE_START_READ_FAILED", "the authorized request could not be read; no outcome is known; recover the request by its id")
		return
	}
	applied, err := s.apply(r.Context(), "api", "force-start:"+key+":"+request.RequestID, fact)
	if err != nil {
		s.logRequestFailure(r, err, "api: apply Force start")
		s.writeFailure(w, r, http.StatusServiceUnavailable, "FORCE_START_APPLY_FAILED", "Force start has no settled answer; recover the request by its id")
		return
	}
	decision, err := store.ReadOnly(r.Context(), s.pool, "read the Force start decision", func(ctx context.Context, tx pgx.Tx) (*record.ForceStartDecision, error) {
		return s.records.ForceStartDecision(ctx, tx, request.RequestID)
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read the Force start decision")
		s.writeFailure(w, r, http.StatusServiceUnavailable, "FORCE_START_READ_FAILED", "the decision could not be read; recover the request by its id")
		return
	}
	if decision == nil || decision.Result.Issue != key || decision.Request.Project != s.dispatchProject {
		if applied.Refusal != nil {
			s.writeFailure(w, r, applied.Refusal.Status, applied.Refusal.Code, applied.Refusal.Message)
			return
		}
		s.writeFailure(w, r, http.StatusConflict, "FORCE_START_UNAVAILABLE", "no authoritative Force start decision was recorded")
		return
	}
	s.writeAnswer(w, r, AnswerForceStart, http.StatusOK, decision.Result)
}
