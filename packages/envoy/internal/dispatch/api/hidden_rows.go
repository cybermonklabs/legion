package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) requireCallerReads(w http.ResponseWriter, r *http.Request, missing error, of projectPath) bool {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	readable, err := s.callerReadsRow(r, caller, of)
	if err == nil && !readable {
		err = s.hiddenRowRefusal(r, missing)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	markReadCheckPassed(r.Context())
	return true
}

func (s *server) callerReadsRow(r *http.Request, caller model.Actor, of projectPath) (bool, error) {
	viewer, err := s.hiddenRowViewer(r, caller)
	if err != nil {
		return false, err
	}
	found, sees, err := readSightRow(r.Context(), s.deps.Store.Pool, of, r, viewer)
	return found && sees, err
}

func (s *server) hiddenRowViewer(r *http.Request, caller model.Actor) (model.Viewer, error) {
	return rowReader(r.Context(), s.deps.Store.Pool, caller, caller.Credential, func() (model.Viewer, error) {
		return s.requestViewer(requestWithViewer(r, caller).Context())
	})
}

func rowReader(ctx context.Context, q queryer, caller model.Actor, credential *model.Credential, credentialReads func() (model.Viewer, error)) (model.Viewer, error) {
	if readsAsItsPerson(credential) {
		return personViewer(ctx, q, caller)
	}
	return credentialReads()
}

func (caller ruleCaller) rowViewer(ctx context.Context, q queryer) (model.Viewer, error) {
	return rowReader(ctx, q, caller.actor, caller.credential, func() (model.Viewer, error) { return caller.viewer, nil })
}

func personViewer(ctx context.Context, q queryer, caller model.Actor) (model.Viewer, error) {
	return access.RecordedViewer(asof.WithoutCut(ctx), q, caller)
}

func readsAsItsPerson(credential *model.Credential) bool {
	return credential != nil && credential.ApproveOnly
}

func (s *server) hiddenRowRefusal(r *http.Request, missing error) error {
	covers, scoped := s.callerProject(r)
	if !scoped {
		return missing
	}
	token := resolvedCredential(r.Context())
	return outsideScopeRefusal(covers, token != nil && token.Delegated)
}
