package artifacts

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Versions is GET /api/v2/artifacts/{id}/versions.
var Versions = routing.Declare(Operations, routing.Operation[VersionsInput, VersionsOutput]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/artifacts/{id}/versions",
		Description: "List an artifact's versions: " +
			"no markdown; token is a file's or a picture's version token, which an upload replacing " +
			"that version names as its precondition, and a document's version carries none. sort=number (the default, " +
			"oldest first) or -number. limit 1 to 200 (default 50) and offset. GET " +
			"/api/v2/artifacts/{id}/versions/{number} reads one. 404 ARTIFACT_NOT_FOUND.",
	},
	Policy: routing.Policy{
		Caller:       routing.Caller{Kind: routing.CallerSignedIn},
		Versions:     routing.OnlyV2,
		Sight:        routing.SightPath,
		Resource:     "versions",
		Kind:         routing.KindCollection,
		Key:          "{number}",
		IDs:          &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
		Read:         wirekit.AnswersAtACut(wirekit.ReadNoHistory, "At a cut the route lists the versions made by then, and total counts them. "+wirekit.AsOfRemovedDocumentAtACut),
		AbsentFields: []absent.Field{},
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			wirekit.DocumentMissingRefusal,
			wirekit.DocumentDeletedRefusal,
		},
	},
})

type VersionsInput struct {
	routing.Chain
	ID string `path:"id"`
	routing.PastTime
	Limit  int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset int    `query:"offset" minimum:"0" default:"0"`
	Sort   string `query:"sort" enum:"number,-number" default:"number"`
}

// VersionsOutput is one page of an artifact's versions.
type VersionsOutput struct {
	Body dispatchwire.Page[model.Version]
}
