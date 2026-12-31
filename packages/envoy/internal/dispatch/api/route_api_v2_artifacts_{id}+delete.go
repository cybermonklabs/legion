package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/artifacts/{id}", Caller: core.CallerRule{Kind: core.CallerArtifactDeleteForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightPathForAPI,
		Description: artifactDeleteRouteDescription + permanentArtifactRemovalDescription,
		Handler:     (&server{Server: s}).deleteArtifactV2,
		Resource:    "artifacts", Kind: core.KindItemForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		IDs: v2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, deletedKindRefusal, notDeletableRefusal, core.IssueClosedRefusal,
			{Condition: apicode.ArtifactRemovalWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.ArtifactTouched, Code: apicode.ArtifactNotUntouched},
			{Condition: apicode.ProjectDocumentRemoved, Code: apicode.ArtifactProjectDocument},
			core.TransactionPastBoundRefusal, core.CommitPastBoundRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
})
