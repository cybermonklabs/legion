package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func (s *server) getBlockLinks(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	caller, err := s.graphReader(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := r.URL.Query()
	documents, err := s.blockLinkDocuments(r.Context(), caller, [2]string{query.Get("from"), query.Get("to")}, apicode.NotFound)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	links, err := refs.BlockLinks(r.Context(), s.deps.Store.Pool, caller.Reader(), documents[0].ID, documents[1].ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, model.BlockLinks{From: documents[0], To: documents[1], Links: links})
}

func (s *server) blockLinkDocuments(ctx context.Context, caller model.Actor, raws [2]string, notFound apicode.Code) ([2]model.GraphNode, error) {
	var documents [2]model.GraphNode
	for index, param := range [2]string{"from", "to"} {
		raw := strings.TrimSpace(raws[index])
		ref, err := s.blockLinksReference(param, raw)
		if err != nil {
			return documents, err
		}
		document, found, err := documentAtAddress(ctx, s.deps.Store.Pool, caller.Reader(), text.TargetID(ref))
		if err != nil {
			return documents, err
		}
		if !found {
			return documents, errorf(notFound, "no document %s", raw)
		}
		documents[index] = document
	}
	return documents, nil
}

func (s *server) blockLinksReference(param, raw string) (text.Ref, error) {
	ref, ok := text.ParseRef(raw, s.deps.Origins)
	if !ok || ref.Kind != "artifact" || ref.Session != "" {
		return text.Ref{}, errorf(apicode.InvalidReference, "%s must name a document: dispatch://KEY/spec, dispatch://KEY/artifact/<slug> or dispatch://PROJECT/artifact/<slug>", param)
	}
	return ref, nil
}
