package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/artifacts/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Correct a document's title name. It writes the name alone - the slug, the " +
			"reference key it gives and the role the document plays do not move - appends artifact.renamed, and answers " +
			"the artifact as GET /api/v2/artifacts/{id} reads it. The event records the writer: a session names itself in " +
			"actor where its credential proves none; a person's own credential - a browser cookie, or a personal token " +
			"holding the person scope - is that person and names nothing. A name another of the owner's artifacts holds by name or " +
			"slug is 409 ARTIFACT_NAME_TAKEN, a name whose slug is one of the documents Dispatch makes itself for an " +
			"issue, on an issue's document that is not that one, 400 " +
			"ARTIFACT_ROLE_NAME, the issue's spec 400 ARTIFACT_PRIMARY, an artifact that is no " +
			"document 400 ARTIFACT_KIND_MISMATCH, a name that is empty or too long 400 INVALID_ARTIFACT, a closed issue's " +
			"document 409 ISSUE_CLOSED; 404 ARTIFACT_NOT_FOUND.",
		Going:    goingapi.Declared{Row: "Rename", Example: "rename the design doc to API design"},
		Handler:  (&Server{Server: s}).renameArtifactV2,
		Resource: "artifacts", Kind: core.KindItemForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: renameArtifactInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: documentkit.ArtifactV2{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, roleDocumentNameRefusal, core.OwnerBusyRefusal,
			{Condition: apicode.ArtifactNameHeld, Code: apicode.ArtifactNameTaken},
			{Condition: apicode.SpecRenamed, Code: apicode.ArtifactPrimary},
			{Condition: apicode.RenamedNotDocument, Code: apicode.ArtifactKindMismatch},
			{Condition: apicode.ArtifactNameInvalid, Code: apicode.InvalidArtifact},
			{Condition: apicode.IssueDocumentNamedDecisions, Code: apicode.DecisionsAreNodes},
		},
		RefusalForm: core.RefusalProblem,
	}
})
