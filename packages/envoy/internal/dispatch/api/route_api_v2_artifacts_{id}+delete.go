package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/artifacts/{id}", Caller: routing.Caller{Kind: routing.CallerArtifactDelete}, Versions: routing.OnlyV2,
		Sight:       routing.SightPath,
		Description: documents.ArtifactDeleteRouteDescription + documents.PermanentArtifactRemovalDescription,
		Handler:     (&server{Server: s}).deleteArtifactV2,
		Resource:    "artifacts", Kind: routing.KindItem, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, documents.DeletedKindRefusal, notDeletableRefusal, core.IssueClosedRefusal, core.OwnerBusyRefusal,
			{Condition: apicode.ArtifactRemovalWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.ArtifactTouched, Code: apicode.ArtifactNotUntouched},
			{Condition: apicode.ProjectDocumentRemoved, Code: apicode.ArtifactProjectDocument},
			documentkit.TransactionPastBoundRefusal, documentkit.CommitPastBoundRefusal,
		},
	}
})
