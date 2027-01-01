package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/versions", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Name a document's current version, a bearer naming its session in actor: a new " +
			"named version of the live document, and artifact.version appended. Answers 201 the version. 400 " +
			"INVALID_VERSION for a blank summary, 400 NOT_DOCUMENT, 409 ISSUE_CLOSED, 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).createNamedVersionV2,
		Resource: "versions", Kind: routing.KindCollection, Key: "{number}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: CreateVersionInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: model.Version{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: core.DocumentWriteRefusals(core.PlanDocumentWriteRefusals(
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal, core.OwnerBusyRefusal,
			apicode.Refusal{Condition: apicode.VersionSummaryBlank, Code: apicode.InvalidVersion},
		)...),
		RefusalForm: routing.RefusalProblem,
	}
})
