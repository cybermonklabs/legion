package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/artifacts", Caller: routing.Caller{Kind: routing.CallerOwnSession}, Versions: routing.OnlyV2, ProjectOf: routing.ProjectPathSession,
		Sight: routing.SightPath,
		Description: "Upload a file or image to an agent's conversation: ref_key agent/<session_id>/<slug>, addressed " +
			"dispatch://agent/<session_id>/artifact/<slug>. " + core.ArtifactUploadText + " A conversation holds files and " +
			"images only. " + fileUploadPreconditionText + " " +
			core.ArtifactUploadAnswerText + " " +
			core.ArtifactUploadRefusals(", a markdown document, as JSON content or a text/markdown file") +
			" No event is appended. A caller whose credential proves a session of its own uploads only into that " +
			"session: any other session_id is 403 SESSION_SCOPE; a session_id that is no session id is 400 " +
			"INVALID_SESSION_ID, for a caller that sees every row, and a caller that does not gets the 404 of a " +
			"conversation it may not read first, whatever the session_id's shape.",
		Handler:  (&Server{Server: s}).uploadAgentArtifactV2,
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Body: routing.RequestBody{Kind: routing.BodyUpload, Type: core.JsonAgentArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: core.ArtifactUploadV2{},
			Refusals: core.UploadPreconditionRefusalAnswers(),
		},
		Scope: routing.ScopeSession, SessionPath: "session_id",
		Replay: core.ReplayKeptOrRecovered(s, s.ReplayUpload(s.ReplayedUploadV2)),
		Refusals: core.UploadBodyRefusals(core.SessionIDMalformedRefusal, core.DocumentPreconditionRefusal, core.OwnerBusyRefusal,
			apicode.Refusal{Condition: apicode.UploadTextNotUTF8, Code: apicode.InvalidUTF8}),
		RefusalForm: routing.RefusalProblem,
	}
})
