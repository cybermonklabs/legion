package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type conversationNodesQuery struct {
	After string `query:"after"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/conversation-nodes", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, ProjectOf: projectPathIssue, Read: readNoHistory,
		Description: "Read the requirement and check nodes authored on this issue, with their current states, sources, served requirements and revisions. Follow next as after for the next page.",
		Handler:     s.readConversationNodes, Resource: "conversation-nodes", Kind: kindCollection,
		Query: conversationNodesQuery{}, Shape: routeShape{Status: http.StatusOK, Response: refs.ConversationPage{}},
	}
})

func (s *server) readConversationNodes(w http.ResponseWriter, r *http.Request) {
	reader, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return
	}
	reader.Viewer = &viewer
	ctx, issue := r.Context(), r.PathValue("key")
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.requireIssueExists(ctx, issue); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	page, err := refs.ReadConversationPage(ctx, pool, reader, issue, r.URL.Query().Get("after"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	page.MaySettle = graphstore.MaySettleConversationNode(reader)
	page.MayWrite = reader.Credential.Holds(model.ScopePerson)
	WriteJSON(w, http.StatusOK, page)
}
