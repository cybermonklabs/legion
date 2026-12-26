package api

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type conversationNodesQuery struct {
	After     string `query:"after"`
	Kind      string `query:"kind" enum:"requirement,check"`
	Ancestors bool   `query:"ancestors"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/conversation-nodes", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, ProjectOf: projectPathIssue, Read: readNoHistory,
		Description: "Read the requirement and check nodes authored on this issue with their states, sources, served requirements and revisions. Select one kind with kind. For requirements only, ancestors includes eligible ancestor issues the caller may read. Follow next as after for the next page.",
		Handler:     s.readConversationNodes, Resource: "conversation-nodes", Kind: kindCollection,
		Query: conversationNodesQuery{}, Shape: routeShape{Status: http.StatusOK, Response: refs.ConversationPage{}},
		Refusals: []apicode.Refusal{{Condition: apicode.ConversationOperationInvalid, Code: apicode.NodeOperationInput}},
	}
})

func (s *server) readConversationNodes(w http.ResponseWriter, r *http.Request) {
	bound, ok := s.requestWithBoundLogin(w, r)
	if !ok {
		return
	}
	r = bound
	reader, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	ctx, issue := r.Context(), r.PathValue("key")
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := v2Query[conversationNodesQuery](r)
	read := refs.ConversationRead{Kind: query.Kind, After: query.After, Ancestors: query.Ancestors}
	if (read.Kind != "" && !graphstore.IsConversationNode(read.Kind)) || (read.Ancestors && read.Kind != graphstore.KindRequirement) {
		s.writeHandlerError(w, r, errorf(apicode.NodeOperationInput, "ancestors can be read with kind=requirement"))
		return
	}
	var page refs.ConversationPage
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		viewer, err := access.Resolve(ctx, tx, reader)
		if err != nil {
			return err
		}
		var project string
		err = tx.QueryRow(ctx, `select project_key from issues where key=$1`, issue).Scan(&project)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !viewerReads(viewer, project) {
			return errorf(apicode.IssueNotFound, "no issue %q", issue)
		}
		if err != nil {
			return err
		}
		reader.Viewer = &viewer
		var readErr error
		page, readErr = refs.ReadConversationPage(ctx, tx, reader, issue, read)
		return readErr
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	page.MaySettle = graphstore.MaySettleConversationNode(reader)
	page.MayWrite = reader.Credential.Holds(model.ScopePerson)
	WriteJSON(w, http.StatusOK, page)
}
