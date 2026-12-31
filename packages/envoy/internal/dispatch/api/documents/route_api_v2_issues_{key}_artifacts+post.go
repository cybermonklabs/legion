package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Upload an issue document or file. " + core.ArtifactUploadText + " " + core.ArtifactUploadPreconditionText +
			" " + artifactUploadRoleText + " " + core.ArtifactUploadAnswerText + " " + core.ArtifactUploadRefusals("") + " " + core.DocumentLiveRefusalText +
			" The write's advice rides the answer. 409 ISSUE_CLOSED for a closed issue and 404 ISSUE_NOT_FOUND for one " +
			"that does not exist, both decided before the body is stored to disk or parsed; the body is still read and " +
			"discarded before the answer, and a body past the upload's bound is answered 413 REQUEST_TOO_LARGE instead.",
		Handler:  (&Server{Server: s}).uploadIssueArtifactV2,
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Body: routing.RequestBody{Kind: routing.BodyUpload, Type: core.JsonArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: core.ArtifactUploadV2{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{core.DocumentWriteAdvice{}}, Refusals: core.UploadPreconditionRefusalAnswers(),
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		WritesContent:      true,
		Replay:             core.ReplayKeptOrRecovered(s, s.ReplayUpload(s.ReplayedUploadV2)),
		RefusesClosedOwner: true,
		Refusals: core.DocumentContentRefusals(
			core.UploadBodyRefusals(core.IssueMissingRefusal, core.DocumentPreconditionRefusal, core.DocumentLiveRefusal, roleDocumentNameRefusal, core.DocumentDeletedRefusal,
				core.EarlierPageRefusedRefusal, core.DeletedSinceReadRefusal)...,
		),
	}
})
