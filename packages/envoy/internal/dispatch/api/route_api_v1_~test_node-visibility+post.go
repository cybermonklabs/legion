package api

import (
	"context"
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
	Sight:       sightDeployment,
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

var nodeVisibilityNodeSQL = `select ` + graphstore.NodeColumnsOf("n") + `
	from graph_nodes n where n.kind = $1 and n.id = $2 for no key update`

// setNodeVisibility is POST /api/v1/_test/node-visibility: no route of Dispatch changes a node's
// visibility, since every writer writes project, and a check that times such a change on the
// server's own access log needs a route that makes it. It locks and reads the node's row before
// copying it, then writes it again through graphstore.Write with every column but the visibility,
// which the write moves and states as the node's visibility attribute, with no event. A concurrent
// writer's committed state and attributes stay, as does the row's author. The locked row uses
// graphstore's scanner so its attributes keep the typed shape its supertag declares.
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
	defer func() { _ = tx.Rollback(context.Background()) }()
	node, err := graphstore.ScanAnyNode(tx.QueryRow(ctx, nodeVisibilityNodeSQL, input.Kind, input.ID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, r, apicode.NotFound, "the store holds no node "+input.Kind+"/"+input.ID)
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	node.Visibility, node.SourceEvent = input.Visibility, graphstore.NoEvent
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
