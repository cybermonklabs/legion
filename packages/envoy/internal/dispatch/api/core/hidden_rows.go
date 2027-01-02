package core

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) RequireCallerReads(w http.ResponseWriter, r *http.Request, missing error, of routing.ProjectPath) bool {
	hidden, err := s.RefuseHiddenRow(r, missing, of)
	if err == nil {
		return true
	}
	if replay, keyed := w.(*ReplayedRefusal); keyed && hidden {
		replay.Hidden = true
	}
	s.WriteHandlerError(w, r, err)
	return false
}

// RefuseHiddenRow refuses a caller who may not read the row that the path names. hidden says that
// this is why, and that the error is no failure of the check.
func (s *Server) RefuseHiddenRow(r *http.Request, missing error, of routing.ProjectPath) (hidden bool, err error) {
	caller, _, admitted := AdmittedCallerOf(r)
	if !admitted {
		return false, ErrNoAdmittedCaller
	}
	switch readable, err := s.CallerReadsRow(r, caller, of); {
	case err != nil:
		return false, err
	case !readable:
		return true, s.hiddenRowRefusal(r, missing)
	}
	MarkReadCheckPassed(r.Context())
	return false, nil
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
