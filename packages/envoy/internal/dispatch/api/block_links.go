package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// getBlockLinks lists the links from blocks of the document ?from= names to blocks of the
// document ?to= names (one document may be both), newest first: each with both block nodes, its
// edge kind, and when and in which version of its document the source block first held it. A link
// counts only while both of its blocks are current blocks of their documents.
func (s *server) getBlockLinks(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	viewer, held, err := s.heldViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var sees *model.Viewer
	if held {
		sees = &viewer
	}
	query := r.URL.Query()
	documents, err := s.blockLinkDocuments(r.Context(), caller, sees, [2]string{query.Get("from"), query.Get("to")}, apicode.NotFound)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	links, err := refs.BlockLinks(r.Context(), s.deps.Store.Pool, caller.Recorded(), documents[0].ID, documents[1].ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, model.BlockLinks{From: documents[0], To: documents[1], Links: links})
}

// blockLinkDocuments is the document nodes the from and the to of a block-links read name, in
// that order, each read by documentAtAddress as caller's recorded actor may see it, and for a sees
// that is not nil held to what that viewer may read (access.DocumentClause, artifactReadableNow),
// so every link the read answers is between two documents it may read. A reference that names no
// document, or one it may not read, is answered with notFound, which is NOT_FOUND under /api/v1
// and ARTIFACT_NOT_FOUND under /api/v2; the from is answered before the to.
func (s *server) blockLinkDocuments(ctx context.Context, caller model.Actor, sees *model.Viewer, raws [2]string, notFound apicode.Code) ([2]model.GraphNode, error) {
	var documents [2]model.GraphNode
	for index, param := range [2]string{"from", "to"} {
		raw := strings.TrimSpace(raws[index])
		ref, err := s.blockLinksReference(param, raw)
		if err != nil {
			return documents, err
		}
		document, found, err := documentAtAddress(ctx, s.deps.Store.Pool, caller.Recorded(), text.TargetID(ref))
		if err != nil {
			return documents, err
		}
		if found && sees != nil {
			if found, err = artifactReadableNow(ctx, s.deps.Store.Pool, *sees, document.ID); err != nil {
				return documents, err
			}
		}
		if !found {
			return documents, errorf(notFound, "no document %s", raw)
		}
		documents[index] = document
	}
	return documents, nil
}

// blockLinksReference is the reference raw, given as the query parameter param, to an issue's or
// a project's document, parsed as GET /api/v1/references parses one (text.ParseRef, whatever the
// length of its name). Anything else is 400 INVALID_REFERENCE. A retired document's address names
// the document still, whose blocks stay readable (documentAtAddress).
func (s *server) blockLinksReference(param, raw string) (text.Ref, error) {
	ref, ok := text.ParseRef(raw, s.deps.Origins)
	if !ok || ref.Kind != "artifact" || ref.Session != "" {
		return text.Ref{}, errorf(apicode.InvalidReference, "%s must name a document: dispatch://KEY/spec, dispatch://KEY/artifact/<slug> or dispatch://PROJECT/artifact/<slug>", param)
	}
	return ref, nil
}
