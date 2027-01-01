package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/artifacts/{id}", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Remove a document of an open issue that is still untouched: made by typing a title and never " +
			"written in (the person scope; any other credential is 403 OAUTH_SCOPE_REQUIRED). The removal is permanent. " +
			"It answers 204, appends artifact.removed on the issue and deletes the artifact row. " +
			"Dispatch keeps the room state row marked removed so a process that missed the removal can read it. " +
			"It creates no restorable delete mark. The document's name takes a new upload and no restore brings it back. " +
			"A document that holds writing or a later version, an edit that has not settled, or a comment, ask, review, approval " +
			"request, check result, read mark or link from anything in Dispatch is 409 ARTIFACT_NOT_UNTOUCHED, saying " +
			"which of those it is; the issue's spec, a document that plays a role and an artifact that is no document " +
			"read the same refusal; a project's document is 400 ARTIFACT_PROJECT_DOCUMENT; a closed issue's 409 " +
			"ISSUE_CLOSED. A document a database holds marked deleted answers 204 and nothing changes. A removal " +
			"stopped at the 5 s bound of one server transaction before its commit, behind another writer, is 503 " +
			"TRANSACTION_TIMEOUT and removed nothing; one whose bound ends while its commit runs is 503 " +
			"TRANSACTION_OUTCOME_UNKNOWN, and a read of the document shows whether it went. Sending either again is " +
			"safe. 404 ARTIFACT_NOT_FOUND.",
		Going:    goingapi.Declared{Row: "Remove", Example: "delete the old rollout notes document"},
		Handler:  (&Server{Server: s}).removeArtifact,
		Resource: "artifacts", Kind: routing.KindItem, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.OwnerBusyRefusal,
			{Condition: apicode.ArtifactTouched, Code: apicode.ArtifactNotUntouched},
			{Condition: apicode.ProjectDocumentRemoved, Code: apicode.ArtifactProjectDocument},
			documentkit.TransactionPastBoundRefusal, documentkit.CommitPastBoundRefusal,
		},
		RefusalForm: routing.RefusalProblem,
	}
})
