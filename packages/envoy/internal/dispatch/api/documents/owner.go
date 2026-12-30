package documents

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) documentOwnerFromRequest(ctx context.Context, q core.Queryer, r *http.Request, deleted core.DeletedDocument) (model.Artifact, core.Owner, error) {
	return s.DocumentOwnerOf(ctx, q, r.PathValue("id"), core.RequestAPIVersion(r), deleted)
}
