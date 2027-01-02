package conversations

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"fmt"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"net/http"
)

func (s *Server) postGraphReader(ctx context.Context, caller model.Actor, id string) (model.Actor, error) {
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

func (s *Server) ReadsProjectOf(w http.ResponseWriter, r *http.Request, resolve core.ProjectResolver, missing error) bool {
	_, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return false
	}
	stop := core.AuthTimeOf(r.Context()).Span()
	project, _, err := resolve(r.Context(), s.Deps.Store.Pool, r)
	stop()
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
		return false
	}
	if project == "" || !viewer.Reads(project) {
		s.WriteHandlerError(w, r, missing)
		return false
	}
	return true
}
