package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func (s *Server) getArtifactReferences(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	artifact, err := core.LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	outgoing, err := refs.Outgoing(r.Context(), s.Deps.Store.Pool, who, artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader, err := s.GraphReader(r.Context(), who)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	referencedBy, err := refs.ReferencedBy(r.Context(), s.Deps.Store.Pool, reader, artifact.RefKey, s.Deps.Origins)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := ArtifactReferencesRead{
		Outgoing:     seenOutgoing(r.Context(), outgoing),
		ReferencedBy: displaymodel.ReferencedByWithTrees(seenReferencedBy(r.Context(), referencedBy)),
	}
	for i := range answer.Outgoing {
		if artifact := answer.Outgoing[i].Artifact; artifact != nil {
			projected := core.VisibleArtifactAttribution(r.Context(), *artifact)
			answer.Outgoing[i].Artifact = &projected
		}
	}
	registerBacklinkExcerpts(answer.ReferencedBy, texttrees.Wanted(r))
	routing.WriteJSON(w, http.StatusOK, answer)
}
