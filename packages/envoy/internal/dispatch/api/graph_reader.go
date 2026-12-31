package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) readsDocumentProjectOf(w http.ResponseWriter, r *http.Request, resolve core.ProjectResolver, hidden http.HandlerFunc) (*http.Request, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return r, false
	}
	stop := core.AuthTimeOf(r.Context()).Span()
	project, _, err := resolve(asof.WithoutCut(r.Context()), s.Deps.Store.Pool, r)
	stop()
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
		return r, false
	}
	if project == "" {
		return r, true
	}
	r = core.RequestWithViewer(r, caller)
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return r, false
	}
	if !viewer.Reads(project) {
		hidden(w, r)
		return r, false
	}
	return r, true
}

func (s *server) postGraphReader(ctx context.Context, caller model.Actor, id string) (model.Actor, error) {
	reader, err := s.GraphReader(ctx, caller)
	if err != nil {
		return model.Actor{}, err
	}
	_, owner, _, _, err := core.DirectPostOwner(ctx, s.Database(), id)
	if err != nil || owner == "" {
		return reader, err
	}
	return asPostOwner(reader, &owner), nil
}

func asPostOwner(reader model.Actor, owner *string) model.Actor {
	if owner == nil {
		return reader
	}
	return model.Actor{Kind: "session", ID: *owner, Proven: true, Viewer: reader.Viewer}
}

func boundReader(ctx context.Context, caller model.Actor, viewer model.Viewer) model.Actor {
	if held, carried := core.ViewerFrom(ctx); carried {
		viewer = held
	}
	caller.Viewer = &viewer
	return caller
}
