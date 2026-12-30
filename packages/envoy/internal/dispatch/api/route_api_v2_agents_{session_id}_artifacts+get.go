package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/artifacts", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI, ProjectOf: core.ProjectPathSessionForAPI,
		Sight: core.SightUntilPrivateForAPI,
		Read:  core.ReadNoHistory,
		Description: "List the files and images of an agent's conversation, oldest first. " + core.ArtifactRowText +
			" slug=<slug> keeps the one at ref_key agent/<session_id>/<slug>, as dispatch://agent/<session_id>/artifact/<slug> " +
			"names it; a conversation holds no document, so no file name is matched. limit 1 to 200 (default 50) and offset" +
			". A session Dispatch holds no file of answers the empty list; a session_id that " +
			"is empty or holds /, ?, #, whitespace, a control character or <>\"'`[]| is 400 INVALID_SESSION_ID. The list " +
			"that names no slug is part of the conversation, so it needs the person scope (403 OAUTH_SCOPE_REQUIRED)" +
			", as GET " +
			"/api/v1/agents/{session_id}/artifacts does; the read of one file by its slug needs no more than GET " +
			"/api/v1/agents/{session_id}/artifacts/{slug} does.",
		OwnerRules: []store.OwnerRule{store.OwnerFindsOutsidersFiles},
		Handler:    (&server{Server: s}).listAgentArtifactsV2,
		Resource:   "artifacts", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       agentArtifactsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[core.ArtifactV2]{}},
		Authorities: []core.AuthorityRuleForAPI{agentArtifactListAuthority},
		Refusals: core.ListRefusals(sessionIDMalformedRefusal, core.ActingSessionMismatchRefusal,
			apicode.Refusal{Condition: apicode.AgentArtifactListWithoutPersonScope, Code: apicode.OAuthScopeRequired}),
	}
})
