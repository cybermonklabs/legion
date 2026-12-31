package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/asks", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/artifacts/{id}/asks"), "At a cut the route lists the document's asks that existed then, "+
			"each at its newest state event at or before the cut, with its newest reply at the cut, and total counts them. "+
			"include=thread gives each thread as it stood at the cut. At a cut include=mark is 400 "+contracts.DispatchAsOfNotServed+"."),
		Description: "List a project document's asks, oldest first, each as GET /api/v2/asks answers it. state=all " +
			"(the default), open, answered or resolved. " + core.AskRowText + " " + core.IncludedPageLimitText(core.V2AskList, documentAsksV2Query{}) +
			" an issue's document is 400 ARTIFACT_LINKED, its asks being GET " +
			"/api/v2/issues/{key}/asks, and a file of an agent's conversation 400 ARTIFACT_AGENT_OWNED; 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&server{Server: s}).listDocumentAsksV2,
		Resource: "asks", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       documentAsksV2Query{},
		List:        core.V2AskList,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.AskV2]{}},
		Authorities: []core.AuthorityRuleForAPI{core.AskMarkAuthority},
		IDs:         core.V2DocumentIDs(),
		AbsentFields: slices.Concat(asof.StillRequiring(core.SharedWithInboxRow, asof.AskFields("/items/*"),
			"/items/*/approval/documents", "/items/*/anchor/block_id", "/items/*/question",
			"/items/*/options", "/items/*/multiple", "/items/*/urgency",
		), asof.StillRequiring(core.SharedWithInboxRow, asof.RouteReachFields("/items/*/thread"),
			"/items/*/thread/route_status", "/items/*/thread/route_holder", "/items/*/thread/route_status_reason",
		), asof.StillRequiring(core.SharedWithInboxRow, asof.CommentFields("/items/*/thread/replies/*"),
			"/items/*/thread/replies/*/body", "/items/*/thread/replies/*/reply_block/text",
			"/items/*/thread/replies/*/reply_block/removed", "/items/*/thread/replies/*/anchor/orphaned",
			"/items/*/thread/replies/*/anchor/block_id", "/items/*/thread/replies/*/deliveries/*/state",
			"/items/*/thread/replies/*/deliveries/*/reply_id", "/items/*/thread/replies/*/deliveries/*/envelope_id",
			"/items/*/thread/replies/*/deliveries/*/resolve_error", "/items/*/thread/replies/*/deliveries/*/created_at",
			"/items/*/thread/replies/*/deliveries/*/delivery", "/items/*/thread/replies/*/deliveries/*/session_id",
		)),
		Refusals:    core.ListRefusals(core.ProjectDocumentRefusals(core.ActingSessionMismatchRefusal, core.FormNotServedAtACutRefusal)...),
		RefusalForm: core.RefusalProblem,
	}
})
