package core

import (
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func MissingRowV1(string) error { return pgx.ErrNoRows }

func (s *Server) RequireCallerReads(w http.ResponseWriter, r *http.Request, missing error, of routing.ProjectPath) bool {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false
	}
	readable, err := s.callerReadsRow(r, caller, of)
	if err == nil && !readable {
		if replay, keyed := w.(*ReplayedRefusal); keyed {
			replay.hidden = true
		}
		err = s.hiddenRowRefusal(r, missing)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	markReadCheckPassed(r.Context())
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

func (s *Server) callerReadsRow(r *http.Request, caller model.Actor, of routing.ProjectPath) (bool, error) {
	viewer, err := s.RequestViewer(RequestWithViewer(r, caller).Context())
	if err != nil {
		return false, err
	}
	if access.SeesEveryRow(viewer) {
		viewer = *model.ServerViewer
	}
	read, held := s.SightOf(of)
	if !held {
		return false, fmt.Errorf("api: no sight rule for row kind %d", of)
	}
	found, sees, err := read(r.Context(), s.Deps.Store.Pool, r, viewer)
	return found && sees, err
}

func (s *Server) hiddenRowRefusal(r *http.Request, missing error) error {
	covers, scoped, err := s.CallerProject(r)
	if err != nil {
		return err
	}
	if !scoped {
		return missing
	}
	return ProjectScopeRefusal(r, ApiRoute{}, covers)
}
