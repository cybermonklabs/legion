package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/artifacts/{id}/rebuild",
	Caller:     core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:      core.SightPathForAPI,
	Description: "Rebuild a document history ygo cannot load from its latest saved markdown; a live document is 409 DOCUMENT_LIVE and one that loads is 409 DOCUMENT_LOADS, whether or not it is retired. A retired document whose history does not load, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; it is 409 DECISIONS_ARE_NODES instead where it is an issue's decisions document: a decision is a `decision` block in the spec." +
		"\n\n" +
		"Rebuild only a document whose durable history cannot load. Reads of that document give 409 " +
		"DOCUMENT_UNLOADABLE.\n\n" +
		"Dispatch deletes the document's updates, checkpoints and snapshots and writes one new update. The " +
		"optional request is {markdown}. Without it, Dispatch uses the latest saved version. Supplied " +
		"Markdown that changes the document creates its next immutable version and an artifact.version event. " +
		"It also moves any open approval request to that version, where the request waits on its agent. " +
		"Dispatch commits these changes in one transaction.\n\n" +
		"Supplied Markdown for a closed issue gives 409 ISSUE_CLOSED. Supplied Markdown is subject to a new " +
		"document's Markdown byte and weighted element limits. If it exceeds them, Dispatch gives 413 " +
		"CAP_EXCEEDED. " +
		core.RouteDescriptionNumbers.Sprintf("Dispatch allows at most %d weighted elements in the supplied and stored Markdown. The stored Markdown can be at most %d MiB. ",
			pmdoc.MaxDocumentElements, pmdoc.MaxDocumentBytes>>20) +
		"An invalid ci_check or ci_repo gives 400 INVALID_CI_CHECK. The latest saved version is not " +
		"subject to new-document size or element limits. From either source, more than " +
		core.RouteDescriptionNumbers.Sprintf("%d", docs.MaxUpdateItems()) + " items in one " +
		"update gives 413 CAP_EXCEEDED with the item count.\n\n" +
		"A refusal or failed rebuild leaves the document unchanged. The report's source_version identifies " +
		"the latest saved version or the new version created from the supplied Markdown.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).rebuildArtifact(arg0, arg1)
	},
	GoingExempt:   core.GoingWriteNoToolYet,
	Successor:     core.SuccessorIs(http.MethodPost, "/artifacts/{id}/rebuilds"),
	WriteClass:    core.ScopeProjectForAPI,
	WritesContent: true,
	ID:            &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: docs.RebuildReport{}, Request: rebuildArtifactInput{},
	},
})
