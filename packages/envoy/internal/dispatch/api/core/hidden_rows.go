package core

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) RequireCallerReads(w http.ResponseWriter, r *http.Request, missing error, of routing.ProjectPath) bool {
	hidden, err := s.callerRowRefusal(r.Context(), r, missing, of)
	if hidden {
		if replay, keyed := w.(*ReplayedRefusal); keyed {
			replay.Hidden = true
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *Server) callerRowRefusal(ctx context.Context, path PathValues, missing error, of routing.ProjectPath) (hidden bool, err error) {
	caller, _, ok := AdmittedCallerIn(ctx)
	if !ok {
		return false, ErrNoAdmittedCaller
	}
	readable, err := s.CallerReadsRow(ctx, path, caller, of)
	if err != nil {
		return false, err
	}
	if !readable {
		return true, hiddenRowRefusal(ctx, missing)
	}
	MarkReadCheckPassed(ctx)
	return false, nil
}

// RowReadRefusal is why the caller that ctx carries may not read the row id of the kind that of
// resolves, and nil where it may: missing for a row that it does not see and for an id of no row.
func (s *Server) RowReadRefusal(ctx context.Context, id string, missing error, of routing.ProjectPath) error {
	if _, err := s.callerRowRefusal(ctx, StepPath{"id": id}, missing, of); err != nil {
		return err
	}
	if _, err := uuid.Parse(id); err != nil {
		return missing
	}
	return nil
}

// IssueReadRefusal is RowReadRefusal for the issue with the key.
func (s *Server) IssueReadRefusal(ctx context.Context, key string) error {
	_, err := s.callerRowRefusal(ctx, StepPath{"key": key}, IssueNotFoundV2(key), routing.ProjectPathIssue)
	return err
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

func (s *Server) CallerReadsRow(ctx context.Context, path PathValues, caller model.Actor, of routing.ProjectPath) (bool, error) {
	viewer, err := s.RequestViewer(WithRequestViewer(ctx, caller))
	if err != nil {
		return false, err
	}
	found, sees, err := ReadCallerRow(ctx, s.Deps.Store.Pool, of, path, viewer)
	return found && sees, err
}

func hiddenRowRefusal(ctx context.Context, missing error) error {
	covers, err := CallerProjectIn(ctx)
	if err != nil {
		return err
	}
	if !covers.Tied() {
		return missing
	}
	delegated, err := delegatedCallerIn(ctx)
	if err != nil {
		return err
	}
	return OutsideScopeRefusal(covers, delegated)
}
