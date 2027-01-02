package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/artifacts", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read: core.AnswersAtACut(core.ReadNoHistory, "At a cut slug=<slug> reads the conversation's file or image as it stood then: its name, "+
			"and its versions made by then, which latest_version and version_count count. One made after the cut is not listed, "+
			"nor is one removed since, whose removal deleted its row. At a cut a list with no slug is 400 "+contracts.DispatchAsOfNotServed+"."),
		Description: "List the files and images of an agent's conversation. sort=created_at, the default, lists the oldest " +
			"first, and sort=-created_at the newest. " + ArtifactRowText +
			" slug=<slug> keeps the one at ref_key agent/<session_id>/<slug>, as dispatch://agent/<session_id>/artifact/<slug> " +
			"names it; a conversation holds no document, so no file name is matched. limit 1 to 200 (default 50) and offset" +
			". A session Dispatch holds no file of, or whose conversation the caller may not read, answers the empty list; a session_id that " +
			"is empty or holds /, ?, #, whitespace, a control character or <>\"'`[]| is 400 INVALID_SESSION_ID. The list " +
			"that names no slug is part of the conversation, so it needs the person scope (403 OAUTH_SCOPE_REQUIRED); the read of one " +
			"file by its slug does not.",
		Handler:  (&Server{Server: s}).listAgentArtifactsV2,
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Query:        agentArtifactsV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[documentkit.ArtifactV2]{}},
		Authorities:  []routing.AuthorityRule{agentArtifactListAuthority},
		AbsentFields: []asof.AbsentField{},
		Refusals: core.ListRefusals(core.SessionIDMalformedRefusal, core.ActingSessionMismatchRefusal, core.FormNotServedAtACutRefusal,
			apicode.Refusal{Condition: apicode.AgentArtifactListWithoutPersonScope, Code: apicode.OAuthScopeRequired}),
	}
})
