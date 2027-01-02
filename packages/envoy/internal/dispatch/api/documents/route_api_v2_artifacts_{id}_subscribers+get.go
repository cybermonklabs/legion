package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/subscribers", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/artifacts/{id}/subscribers"),
		Description: "The sessions subscribed to a project document's topics, and each session with an open unsubscribe " +
			"request on the document that Envoy still knows, for every " +
			"authenticated caller that sees the document's project: unsubscribe_requested true only for a session with " +
			"such a request, removable false where only a broader topic matches and no such request is open, and via the " +
			"first broader topic that matches, also beside one of the document's own. A session the caller may not see " +
			"is not listed. " + core.SessionOrderText +
			"limit 1 to 200 (default 50) and offset. " +
			"An issue's document is 400 ARTIFACT_LINKED, a conversation's file 400 ARTIFACT_AGENT_OWNED; 503 " +
			"ENVOY_UNAVAILABLE or ENVOY_REFILLING when the listener cannot answer; 404 ARTIFACT_NOT_FOUND for a " +
			"document that does not exist or is of a project the caller does not see.",
		Handler:  (&Server{Server: s}).listArtifactSubscribersV2,
		Resource: "subscribers", Kind: routing.KindCollection, Key: "{session_id}",
		Going:       goingapi.Declared{Of: "/artifacts/{id}/subscribers/{session_id}", After: "after", Noun: "agent session", Label: "title"},
		Query:       artifactSubscribersV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[conversationkit.Subscriber]{}},
		IDs:         documentkit.V2DocumentIDs(),
		Refusals:    core.ListRefusals(core.ProjectDocumentRefusals(core.EnvoyListenerRefusals(core.DocumentDeletedRefusal, core.SessionPositionRefusal)...)...),
		RefusalForm: routing.RefusalProblem,
	}
})
