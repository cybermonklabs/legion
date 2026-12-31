package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *server) getBlockLinks(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	documents, links, err := s.readBlockLinks(r.Context(), caller, [2]string{query.Get("from"), query.Get("to")}, apicode.NotFound)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, model.BlockLinks{From: documents[0], To: documents[1], Links: links})
}

func (s *server) readBlockLinks(ctx context.Context, caller model.Actor, raws [2]string, notFound apicode.Code) ([2]model.GraphNode, []model.BlockLink, error) {
	ctx = core.WithRequestViewer(ctx, caller)
	reader, err := s.GraphReader(ctx, caller)
	if err != nil {
		return [2]model.GraphNode{}, nil, err
	}
	documents, err := s.blockLinkDocuments(ctx, reader, raws, notFound)
	if err != nil {
		return documents, nil, err
	}
	links, err := refs.BlockLinks(ctx, s.Deps.Store.Pool, reader.Reader(), documents[0].ID, documents[1].ID)
	if err != nil {
		return documents, nil, err
	}
	for index, document := range documents {
		documents[index] = core.VisibleNodeActors(ctx, document)
	}
	for index := range links {
		links[index].From = core.VisibleNodeActors(ctx, links[index].From)
		links[index].To = core.VisibleNodeActors(ctx, links[index].To)
	}
	return documents, links, nil
}

func (s *server) blockLinkDocuments(ctx context.Context, caller model.Actor, raws [2]string, notFound apicode.Code) ([2]model.GraphNode, error) {
	var documents [2]model.GraphNode
	for index, param := range [2]string{"from", "to"} {
		raw := strings.TrimSpace(raws[index])
		ref, err := s.blockLinksReference(param, raw)
		if err != nil {
			return documents, err
		}
		document, found, err := core.DocumentAtAddress(ctx, s.Deps.Store.Pool, caller.Reader(), text.TargetID(ref))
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

func (s *server) blockLinksReference(param, raw string) (text.Ref, error) {
	ref, ok := text.ParseRef(raw, s.Deps.Origins)
	if !ok || ref.Kind != "artifact" || ref.Session != "" {
		return text.Ref{}, core.Errorf(apicode.InvalidReference, "%s must name a document: dispatch://KEY/spec, dispatch://KEY/artifact/<slug> or dispatch://PROJECT/artifact/<slug>", param)
	}
	return ref, nil
}
