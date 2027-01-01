package graph

import (
	"context"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func (s *Server) getBlockLinks(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	caller, err := s.GraphReader(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := r.URL.Query()
	documents, err := s.blockLinkDocuments(r.Context(), caller, [2]string{query.Get("from"), query.Get("to")}, apicode.NotFound)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	links, err := refs.BlockLinks(r.Context(), s.Deps.Store.Pool, caller.Reader(), documents[0].ID, documents[1].ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, model.BlockLinks{From: documents[0], To: documents[1], Links: links})
}

func (s *Server) blockLinkDocuments(ctx context.Context, caller model.Actor, raws [2]string, notFound apicode.Code) ([2]model.GraphNode, error) {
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
			return documents, core.Errorf(notFound, "no document %s", raw)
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
