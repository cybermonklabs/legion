package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routeDeleteV1ArtifactsId = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/artifacts/{id}",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Remove a document of an open issue that is still untouched: made by typing a title and never written in (the person scope; any other credential is 403 OAUTH_SCOPE_REQUIRED). The body {actor?} that the CLI sends is taken and not read: the person's own credential is who removes. The removal is permanent. It answers 204, appends artifact.removed on the issue and deletes the artifact row. Dispatch keeps the room state row marked removed so a process that missed the removal can read it. It creates no restorable delete mark. The document's name takes a new upload and no restore brings it back. Every lens invoked on the document, and all that stands under each at every depth - its findings, its risks and the lenses on those, those the caller may not see included - goes gone in the same transaction, so no read answers one of them live with nothing to stand on. A document that holds writing or a later version, an edit that has not settled, or a comment, ask, review, approval request, check result, read mark or link from anything in Dispatch is 409 ARTIFACT_NOT_UNTOUCHED, saying which of those it is; the issue's spec, a document that plays a role and an artifact that is no document read the same refusal; a project's document is 400 ARTIFACT_PROJECT_DOCUMENT, since a project document's events are its own and its removal event would need the row the removal deletes; a closed issue's document is 409 ISSUE_CLOSED. A document a database holds marked deleted answers 204 and nothing changes. A removal stopped at the 5 s bound of one server transaction before its commit, behind another writer, is 503 TRANSACTION_TIMEOUT and removed nothing; one whose bound ends while its commit runs is 503 TRANSACTION_OUTCOME_UNKNOWN, and a read of the document shows whether it went. Sending either again is safe. 404 ARTIFACT_NOT_FOUND.",
	OwnerRules:  []store.OwnerRule{store.OwnerChecksDocumentRemoval, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph, store.OwnerWritesTextReferences},
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).removeArtifact(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodDelete, "/artifacts/{id}"),
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true},
})
