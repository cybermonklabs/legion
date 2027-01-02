package core

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

func (s *Server) RequireCallerReads(w http.ResponseWriter, r *http.Request, missing error, of routing.ProjectPath) bool {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false
	}
	readable, err := s.CallerReadsRow(r, caller, of)
	if err == nil && !readable {
		if replay, keyed := w.(*ReplayedRefusal); keyed {
			replay.Hidden = true
		}
		err = s.hiddenRowRefusal(r, missing)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	MarkReadCheckPassed(r.Context())
	return true
}

func (s *Server) RequireReadV2(w http.ResponseWriter, r *http.Request, id string, missing error, of routing.ProjectPath) bool {
	if !s.RequireCallerReads(w, r, missing, of) {
		return false
	}
	if _, err := uuid.Parse(id); err != nil {
		s.WriteHandlerError(w, r, missing)
		return false
	}
	return true
}

func (s *Server) CallerReadsRow(r *http.Request, caller model.Actor, of routing.ProjectPath) (bool, error) {
	viewer, err := s.RequestViewer(RequestWithViewer(r, caller).Context())
	if err != nil {
		return false, err
	}
	found, sees, err := ReadCallerRow(r.Context(), s.Deps.Store.Pool, of, r, viewer)
	return found && sees, err
}

func (s *Server) hiddenRowRefusal(r *http.Request, missing error) error {
	covers, err := s.CallerProject(r)
	if err != nil {
		return err
	}
	if !covers.Tied() {
		return missing
	}
	delegated, err := DelegatedCaller(r)
	if err != nil {
		return err
	}
	return OutsideScopeRefusal(covers, delegated)
}
