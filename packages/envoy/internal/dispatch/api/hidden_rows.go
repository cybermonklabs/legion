package api

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) requireCallerReads(w http.ResponseWriter, r *http.Request, missing error, of projectPath) bool {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return false
	}
	readable, err := s.callerReadsRow(r, caller, of)
	if err == nil && !readable {
		if replay, keyed := w.(*replayedRefusal); keyed {
			replay.hidden = true
		}
		err = s.hiddenRowRefusal(r, missing)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	markReadCheckPassed(r.Context())
	return true
}

func (s *server) requireUUIDV2(w http.ResponseWriter, r *http.Request, id string, missing error) bool {
	if _, err := uuid.Parse(id); err != nil {
		s.writeHandlerError(w, r, missing)
		return false
	}
	return true
}

func (s *server) callerReadsRow(r *http.Request, caller model.Actor, of projectPath) (bool, error) {
	pool, err := s.readyPool()
	if err != nil {
		return false, err
	}
	viewer, err := s.requestViewer(requestWithViewer(r, caller).Context())
	if err != nil {
		return false, err
	}
	found, sees, err := readCallerRow(r.Context(), pool, of, r, viewer)
	return found && sees, err
}

func readCallerRow(ctx context.Context, q queryer, of projectPath, path pathValues, viewer model.Viewer) (found, sees bool, err error) {
	if access.SeesEveryRow(viewer) {
		viewer = *model.ServerViewer
	}
	return readSightRow(ctx, q, of, path, viewer)
}

func (s *server) hiddenRowRefusal(r *http.Request, missing error) error {
	covers, scoped, err := s.callerProject(r)
	if err != nil {
		return err
	}
	if !scoped {
		return missing
	}
	delegated, err := delegatedCaller(r)
	if err != nil {
		return err
	}
	return outsideScopeRefusal(covers, delegated)
}
