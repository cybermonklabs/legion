package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type createArtifactQuery struct {
	artifactUploadQuery `dispatch:"private"`
	Issue               string `query:"issue"`
	Project             string `query:"project"`
	Agent               string `query:"agent"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	const needsToken = true
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts", Versions: routing.OnlyV2,
		Description: "Upload a document, a file or an image to exactly one owner, which the query names, so that an upload the caller may not make " +
			"is refused before its body is read: issue=<key>, project=<key> for what no issue holds, or agent=<session id> for a conversation, which " +
			"holds files and images only and which a session's own credential reaches as its own alone. An owner in the body is 400 INVALID_BODY. " +
			ArtifactUploadText + " " + replacementTokenText + " " + freeNameText + " " + artifactUploadRoleText + " " + ArtifactUploadAnswerText + " " +
			ArtifactUploadRefusals(", or a markdown document to a conversation") + " " + DocumentLiveRefusalText +
			" 409 ISSUE_CLOSED for a closed issue, 404 ISSUE_NOT_FOUND for an issue and 404 PROJECT_NOT_FOUND for a project that does not exist or that the caller may not see.",
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Query: createArtifactQuery{},
		Body:  routing.RequestBody{Kind: routing.BodyUpload, Type: documentkit.JsonArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: ArtifactUploadV2{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{DocumentWriteAdvice{}}, Refusals: documentkit.UploadPreconditionRefusalAnswers(),
		},
		RefusalForm: routing.RefusalProblem,
		By:          core.CaseChoice{Sent: []string{"issue", "project", "agent"}},
		Cases: core.Cases{
			"issue":   {Entry: issueUploadRow(s, needsToken), Path: map[string]string{"key": "issue"}},
			"project": {Entry: projectUploadRow(s, needsToken), Path: map[string]string{"key": "project"}},
			"agent":   {Entry: agentUploadRow(s, needsToken), Path: map[string]string{"session_id": "agent"}},
		},
	}
})

const replacementTokenText = "The first upload under a name needs no precondition. One under a name or slug that the owner already holds, a " +
	"document, a file or an image, names as precondition {document} the token of the version it replaces (multipart takes the same JSON in the " +
	"precondition field): for a document the token that GET /api/v2/artifacts/{id}?include=text answers, and for a file or an image the one that " +
	"GET /api/v2/artifacts/{id}/versions?sort=-number&limit=1 answers on its version. One that names none is 428 PRECONDITION_REQUIRED and writes " +
	"nothing: the refusal names the version that stands, who wrote it and when, and how to read its token. Dispatch checks the token under the write " +
	"lock, so of two uploads that name one token one is stored. A session whose credential proves its id names none over a file or an image whose " +
	"newest version it made itself. Where Dispatch holds no token, nobody names one: over a document outside the Proof schema, over a file version " +
	"stored without a hash, and over a file that a Markdown upload turns into the issue's plan or verification. " + UploadPreconditionRefusalText
