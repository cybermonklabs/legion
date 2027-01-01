package graph

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *Server) blockLinkDocuments(ctx context.Context, caller model.Actor, raws [2]string) ([2]model.GraphNode, error) {
	var documents [2]model.GraphNode
	for index, param := range [2]string{"from", "to"} {
		raw := strings.TrimSpace(raws[index])
		ref, err := s.blockLinksReference(param, raw)
		if err != nil {
			return documents, err
		}
		document, found, err := graphkit.DocumentAtAddress(ctx, s.Deps.Store.Pool, caller.Reader(), text.TargetID(ref))
		if err != nil {
			return documents, err
		}
		if !found {
			return documents, core.Errorf(apicode.ArtifactNotFound, "no document %s", raw)
		}
		documents[index] = document
	}
	return documents, nil
}

func (s *Server) blockLinksReference(param, raw string) (text.Ref, error) {
	ref, ok := text.ParseRef(raw, s.Deps.Origins)
	if !ok || ref.Kind != "artifact" || ref.Session != "" {
		return text.Ref{}, core.Errorf(apicode.InvalidReference, "%s must name a document: dispatch://KEY/spec, dispatch://KEY/artifact/<slug> or dispatch://PROJECT/artifact/<slug>", param)
	}
	return ref, nil
}
