package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(agentUploadRow)

func agentUploadRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/artifacts", Caller: core.CallerRule{Kind: core.CallerOwnSessionForAPI}, Versions: core.OnlyV2ForAPI, ProjectOf: core.ProjectPathSessionForAPI,
		Sight: core.SightPathForAPI,
		Description: "Upload a file or image to an agent's conversation: ref_key agent/<session_id>/<slug>, addressed " +
			"dispatch://agent/<session_id>/artifact/<slug>. " + ArtifactUploadText + " A conversation holds files and " +
			"images only. " + fileUploadPreconditionText + " " +
			ArtifactUploadAnswerText + " " +
			ArtifactUploadRefusals(", a markdown document, as JSON content or a text/markdown file") +
			" No event is appended. A caller whose credential proves a session of its own uploads only into that " +
			"session: any other session_id is 403 SESSION_SCOPE; a session_id that is no session id is 400 " +
			"INVALID_SESSION_ID, for a caller that sees every row, and a caller that does not gets the 404 of a " +
			"conversation it may not read first, whatever the session_id's shape.",
		Handler:  (&Server{Server: s}).uploadAgentArtifactV2,
		Resource: "artifacts", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyUploadForAPI, Type: JsonAgentArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: ArtifactUploadV2{},
			Refusals: documentkit.UploadPreconditionRefusalAnswers(),
		},
		Scope: core.ScopeSessionForAPI, SessionPath: "session_id",
		Replay: core.ReplayKeptOrRecovered(s, Of(s).ReplayUpload(Of(s).ReplayedUploadV2)),
		Refusals: UploadBodyRefusals(core.SessionIDMalformedRefusal, documentkit.DocumentPreconditionRefusal, core.OwnerBusyRefusal,
			apicode.Refusal{Condition: apicode.UploadTextNotUTF8, Code: apicode.InvalidUTF8},
			apicode.Refusal{Condition: apicode.UploadPastSizeBound, Code: apicode.CapExceededTooLarge}),
		RefusalForm: core.RefusalProblem,
	}
}
