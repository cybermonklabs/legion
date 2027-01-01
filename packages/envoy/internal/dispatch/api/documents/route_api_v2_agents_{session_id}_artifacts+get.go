package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/artifacts", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  core.ReadNoHistory,
		Description: "List the files and images of an agent's conversation, oldest first. " + ArtifactRowText +
			" slug=<slug> keeps the one at ref_key agent/<session_id>/<slug>, as dispatch://agent/<session_id>/artifact/<slug> " +
			"names it; a conversation holds no document, so no file name is matched. limit 1 to 200 (default 50) and offset" +
			". A session Dispatch holds no file of, or whose conversation the caller may not read, answers the empty list; a session_id that " +
			"is empty or holds /, ?, #, whitespace, a control character or <>\"'`[]| is 400 INVALID_SESSION_ID. The list " +
			"that names no slug is part of the conversation, so it needs the person scope (403 OAUTH_SCOPE_REQUIRED)" +
			", as GET " +
			"/api/v1/agents/{session_id}/artifacts does; the read of one file by its slug needs no more than GET " +
			"/api/v1/agents/{session_id}/artifacts/{slug} does.",
		Handler:  (&Server{Server: s}).listAgentArtifactsV2,
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Query:       agentArtifactsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[documentkit.ArtifactV2]{}},
		Authorities: []routing.AuthorityRule{agentArtifactListAuthority},
		Refusals: core.ListRefusals(core.SessionIDMalformedRefusal, core.ActingSessionMismatchRefusal,
			apicode.Refusal{Condition: apicode.AgentArtifactListWithoutPersonScope, Code: apicode.OAuthScopeRequired}),
		RefusalForm: routing.RefusalProblem,
	}
})
