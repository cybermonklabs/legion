package documentkit

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) loadAgentArtifact(ctx context.Context, q core.Queryer, r *http.Request, bySlug artifactSlugLookup) (model.Artifact, error) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		return model.Artifact{}, err
	}
	return bySlug(ctx, q, core.ArtifactTarget{Session: session}, r.PathValue("slug"))
}
