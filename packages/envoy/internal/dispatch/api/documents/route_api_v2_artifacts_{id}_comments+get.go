package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/comments", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.AnswersAtACut(s.DeclaredRead("GET /api/v1/artifacts/{id}/comments"), core.AsOfCommentListAtACut),
		Description: "List a project document's comments, every comment and reply, oldest first, each as the issue " +
			"comment list answers it. limit 1 to 200 (default 50) and offset. The answer " +
			"carries an ETag, which moves for every write the list shows, a delivery attempt that appends no event " +
			"included, and for every page; If-None-Match answers 304. An issue's document is 400 ARTIFACT_LINKED, its " +
			"comments being its issue's, and a file of an agent's conversation 400 ARTIFACT_AGENT_OWNED; 404 " +
			"ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listArtifactCommentsV2,
		Resource: "comments", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query: artifactCommentsV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.ShapedComment]{}},
		IDs:   documentkit.V2DocumentIDs(),
		AbsentFields: asof.StillRequiring(asof.SharedWithInboxRow, asof.CommentFields("/items/*"),
			"/items/*/body", "/items/*/reply_block/text", "/items/*/reply_block/removed",
			"/items/*/anchor/orphaned", "/items/*/anchor/block_id", "/items/*/deliveries/*/state",
			"/items/*/deliveries/*/reply_id", "/items/*/deliveries/*/envelope_id", "/items/*/deliveries/*/resolve_error",
			"/items/*/deliveries/*/created_at", "/items/*/deliveries/*/delivery", "/items/*/deliveries/*/session_id",
		),
		Refusals:    core.ListRefusals(core.ProjectDocumentRefusals()...),
		RefusalForm: core.RefusalProblem,
	}
})
