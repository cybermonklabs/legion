package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/agents/{session_id}/artifacts", ProjectOf: projectPathSession, SessionPath: "session_id",
	Auth:  authAny,
	Sight: SightUntilPrivate,
	Description: fmt.Sprintf("The newest %d files and images of an agent's conversation, newest first (created_at, then id), each as GET /api/v1/agents/{session_id}/artifacts/{slug} reads it, with its versions; [] for a conversation that holds none. An older file is not listed and is still read by its slug. A reference picker lists them under the session, each addressed dispatch://agent/<session_id>/artifact/<slug>. A conversation's files are part of the conversation, so the route needs the person scope and admits exactly the callers GET /api/v1/agents/{session_id}/messages admits, reading session as that route does."+
		" The session query identifies the session the caller acts for, not the conversation named by "+
		"session_id. If the credential proves a different session, this query returns 403 "+
		"ACTOR_SESSION_MISMATCH.",
		agentArtifactsListMax,
	),
	Handler:     (*server).listAgentArtifacts,
	Successor:   successorIs(http.MethodGet, "/agents/{session_id}/artifacts"),
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []artifactRead{}},
})
