package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow { return agentUploadRow(s, false) })

func agentUploadRow(s *core.Server, needsToken bool) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/artifacts", Caller: routing.Caller{Kind: routing.CallerOwnSession}, Versions: routing.OnlyV2, ProjectOf: routing.ProjectPathSession,
		Sight: routing.SightPath,
		Description: "Upload a file or image to an agent's conversation: ref_key agent/<session_id>/<slug>, addressed " +
			"dispatch://agent/<session_id>/artifact/<slug>. " + ArtifactUploadText + " A conversation holds files and " +
			"images only. " + fileUploadPreconditionText + " " + freeNameText + " " +
			ArtifactUploadAnswerText + " " +
			ArtifactUploadRefusals(", a markdown document, as JSON content or a text/markdown file") +
			" No event is appended. A caller whose credential proves a session of its own uploads only into that " +
			"session: any other session_id is 403 SESSION_SCOPE; a session_id that is no session id is 400 " +
			"INVALID_SESSION_ID, for a caller that sees every row, and a caller that does not gets the 404 of a " +
			"conversation it may not read first, whatever the session_id's shape.",
		Recovery: core.RecoverableWrite[core.UploadRecovery]{Write: (&Server{Server: s}).uploadAgentArtifactV2(needsToken), Replay: Of(s).ReplayUpload(Of(s).ReplayedUploadV2), KeepsAnswer: true}.On(s),
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Query: artifactUploadQuery{},
		Body:  routing.RequestBody{Kind: routing.BodyUpload, Type: documentkit.JsonArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: ArtifactUploadV2{},
			Refusals: documentkit.UploadPreconditionRefusalAnswers(),
		},
		Scope: routing.ScopeSession, SessionPath: "session_id",
		Refusals: UploadBodyRefusals(core.SessionIDMalformedRefusal, documentkit.DocumentPreconditionRefusal, documentkit.RevisionMissingRefusal, freeNameRefusal, core.OwnerBusyRefusal, core.DocumentPastSizeBoundRefusal),
	}
}
