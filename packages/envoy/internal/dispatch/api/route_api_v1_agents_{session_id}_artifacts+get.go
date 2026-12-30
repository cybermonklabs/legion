package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/agents/{session_id}/artifacts", ProjectOf: core.ProjectPathSessionForAPI,
	Caller: core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:  core.SightUntilPrivateForAPI,
	Description: fmt.Sprintf("The newest %d files and images of an agent's conversation, newest first (created_at, then id), each as GET /api/v1/agents/{session_id}/artifacts/{slug} reads it, with its versions; [] for a conversation that holds none. An older file is not listed and is still read by its slug. A reference picker lists them under the session, each addressed dispatch://agent/<session_id>/artifact/<slug>. A conversation's files are part of the conversation, so the route needs the person scope and admits exactly the callers GET /api/v1/agents/{session_id}/messages admits, reading session as that route does."+
		" The session query identifies the session the caller acts for, not the conversation named by "+
		"session_id. If the credential proves a different session, or names a person other than the one "+
		"a secrets-broker token proved that session for last, this query returns 403 "+
		"ACTOR_SESSION_MISMATCH.",
		agentArtifactsListMax,
	),
	OwnerRules: []store.OwnerRule{store.OwnerFindsOutsidersFiles},
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).listAgentArtifacts(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/agents/{session_id}/artifacts"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []core.ArtifactRead{}},
})
