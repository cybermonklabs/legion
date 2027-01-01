package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/artifacts/{id}", Caller: core.CallerRule{Kind: core.CallerArtifactDeleteForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightPathForAPI,
		Description: documents.ArtifactDeleteRouteDescription + documents.PermanentArtifactRemovalDescription,
		Handler:     (&server{Server: s}).deleteArtifactV2,
		Resource:    "artifacts", Kind: core.KindItemForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, documents.DeletedKindRefusal, notDeletableRefusal, core.IssueClosedRefusal, core.OwnerBusyRefusal,
			{Condition: apicode.ArtifactRemovalWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.ArtifactTouched, Code: apicode.ArtifactNotUntouched},
			{Condition: apicode.ProjectDocumentRemoved, Code: apicode.ArtifactProjectDocument},
			documentkit.TransactionPastBoundRefusal, documentkit.CommitPastBoundRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
})
