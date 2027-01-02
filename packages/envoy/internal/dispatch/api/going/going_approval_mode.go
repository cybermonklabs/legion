package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type goingApprovalMode struct {
	Mode string `json:"mode" enum:"ask,auto_review"`
}

type goingApprovalModeInput struct {
	Mode string `json:"mode" required:"true" enum:"ask,auto_review"`
}

func (s *Server) getGoingApprovalMode(w http.ResponseWriter, r *http.Request) {
	person, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	mode, err := goingrun.SavedMode(r.Context(), s.StoreOf(r.Context()).Pool, model.CanonicalLogin(person.ID))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, goingApprovalMode{Mode: mode})
}

func (s *Server) putGoingApprovalMode(w http.ResponseWriter, r *http.Request) {
	person, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input goingApprovalModeInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !goingrun.KnownMode(input.Mode) {
		core.WriteError(w, r, apicode.InvalidInput, "mode must be ask or auto_review")
		return
	}
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := goingrun.SaveMode(ctx, tx, model.CanonicalLogin(person.ID), input.Mode); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, goingApprovalMode{Mode: input.Mode})
}
