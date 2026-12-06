package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/node-visibility",
	Auth:        authAny,
	Description: "Test hook: {kind, id, visibility} restates one node's visibility, project or author, through the store's own writer in one transaction, keeping its author and everything else it holds; 204, or 404 NOT_FOUND for a node the store does not hold.",
	Handler:     (*server).setNodeVisibility,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent, Request: nodeVisibilityInput{}},
})

// nodeVisibilityInput is the body of POST /api/v1/_test/node-visibility and of POST
// /api/v2/_test/node-visibility.
type nodeVisibilityInput struct {
	Kind       string `json:"kind" required:"true"`
	ID         string `json:"id" required:"true"`
	Visibility string `json:"visibility" required:"true"`
}

// setNodeVisibility is POST /api/v1/_test/node-visibility: no route of Dispatch changes a node's
// visibility, since every writer writes project, and a check that times such a change on the
// server's own access log needs a route that makes it. It locks and reads the node's row before
// copying it, then writes it again through graphstore.Write with every column but the visibility,
// which the write moves and states as the node's visibility attribute, with no event. A concurrent
// writer's committed state and attributes stay, as does the row's author. The file holds the
// handler beside its declaration and names nothing an earlier build of this package lacks, so a
// check that times the same write on an earlier build's server lays this one file over that build.
func (s *server) setNodeVisibility(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input nodeVisibilityInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Visibility != graphstore.VisibilityProject && input.Visibility != graphstore.VisibilityAuthor {
		writeError(w, r, apicode.InvalidJSON, `visibility must be "project" or "author"`)
		return
	}
	ctx := r.Context()
	tx, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(context.Background())
	node := graphstore.Node{Kind: input.Kind, ID: input.ID, Visibility: input.Visibility, SourceEvent: graphstore.NoEvent}
	var attributes, madeBy []byte
	var project *string
	switch err := tx.QueryRow(ctx, `
		select supertag, state, attributes, made_at, made_by, project_key, parties from graph_nodes where kind = $1 and id = $2 for no key update
	`, input.Kind, input.ID).Scan(&node.Supertag, &node.State, &attributes, &node.MadeAt, &madeBy, &project, &node.Parties); {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, r, apicode.NotFound, "the store holds no node "+input.Kind+"/"+input.ID)
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	if err := json.Unmarshal(attributes, &node.Attributes); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := json.Unmarshal(madeBy, &node.MadeBy); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if project != nil {
		node.Project = *project
	}
	if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, nil); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
