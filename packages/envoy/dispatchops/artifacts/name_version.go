package artifacts

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// NameVersion is POST /api/v2/artifacts/{id}/versions.
var NameVersion = routing.Declare(Operations, routing.Operation[NameVersionInput, NameVersionOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/artifacts/{id}/versions", DefaultStatus: http.StatusCreated,
		Description: "Name a document's current version, a bearer naming its session in actor: a new " +
			"named version of the live document, and artifact.version appended. Answers 201 the version. 400 " +
			"INVALID_VERSION for a blank summary, 400 NOT_DOCUMENT, 409 ISSUE_CLOSED, 404 ARTIFACT_NOT_FOUND.",
	},
	Policy: routing.Policy{
		Caller:    routing.Caller{Kind: routing.CallerSignedIn},
		Versions:  routing.OnlyV2,
		Sight:     routing.SightPath,
		Resource:  "versions",
		Kind:      routing.KindCollection,
		Key:       "{number}",
		Scope:     routing.ScopeProject,
		ProjectOf: routing.ProjectPathArtifact,
		IDs:       &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
		Refusals: wirekit.DocumentRefusals(wirekit.RetiredWriteRefusals(wirekit.PlanDocumentWriteRefusals(
			apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			wirekit.ValueInvalidRefusal, wirekit.DocumentMissingRefusal, wirekit.IssueClosedRefusal, wirekit.DocumentDeletedRefusal,
			wirekit.ArtifactNotDocumentRefusal, wirekit.OwnerBusyRefusal,
			apicode.Refusal{Condition: apicode.VersionSummaryBlank, Code: apicode.InvalidVersion},
		)...)...),
	},
})

// NameVersionInput names the version of the document id that stands.
type NameVersionInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body CreateVersionInput
}

// CreateVersionInput is the name of a version, and who gives it.
type CreateVersionInput struct {
	Summary string       `json:"summary" required:"true"`
	Actor   *model.Actor `json:"actor"`
}

// NameVersionOutput is the version that was stored.
type NameVersionOutput struct{ Body model.Version }
