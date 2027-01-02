package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var RoutePostArtifactsIdRestores = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight: routing.SightPath,
		Description: "Restore a deleted document of a project or of an open or closed issue {actor?}. " +
			artifactMarkActorDescription + "\n\n" +
			"When marked deletion is enabled for the project, restore clears the deleted mark without resetting delete_count. " +
			"It keeps the stored document, versions, comments, asks, reviews, check results and links. " +
			"Restore reopens the asks that delete withdrew when their issue is open. On a closed issue, the asks stay withdrawn, for the issue's reopen to consider. " +
			"On an open issue, an approval request stays resolved, with the reason, when the form check of The Spec (DISPATCH_SPEC_ROOTS) refuses a document version it names. " +
			"It schedules settlement of stored edits and appends artifact.restored to the issue's history or the project document's events. " +
			"It answers 200 with the document. Restoring a live document also answers 200 with the document but changes nothing and appends no event.\n\n" +
			"When marked deletion is disabled for the project, restore answers 409 RESTORE_NOT_AVAILABLE even for a live document. " +
			"It changes no mark, ask, version or event. " +
			"A file, image or agent conversation attachment answers 400 ARTIFACT_KIND_MISMATCH. " +
			"A read-only token gets 403 READ_ONLY_TOKEN. A token that does not cover the project gets 403 PROJECT_SCOPE. " +
			"An artifact the caller cannot see or that does not exist answers 404 ARTIFACT_NOT_FOUND.\n\n" +
			artifactWriteBoundDescription,
		Handler:  (&Server{Server: s}).restoreArtifact,
		Resource: "restores", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.Artifact{}, Also: []routing.StatusBody{{Status: http.StatusConflict}}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, DeletedKindRefusal,
			{Condition: apicode.RestoreWithheld, Code: apicode.RestoreNotAvailable},
			documentkit.TransactionPastBoundRefusal, documentkit.CommitPastBoundRefusal,
		},
	}
})
