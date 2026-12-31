package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/rebuild",
	Caller:  core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:   core.SightPathForAPI,
	Description: "Rebuild a document history ygo cannot load; a live document, and one that a process of another build may hold, is 409 DOCUMENT_LIVE and one that loads is 409 DOCUMENT_LOADS, whether or not it is retired. A retired document whose history does not load, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; it is 409 DECISIONS_ARE_NODES instead where it is an issue's decisions document: a decision is a `decision` block in the spec." +
		"\n\n" +
		"Rebuild only a document whose durable history cannot load. Reads of that document give 409 " +
		"DOCUMENT_UNLOADABLE.\n\n" +
		"Dispatch deletes the document's updates, checkpoints and snapshots and writes one new update. The " +
		"optional request is {markdown}. Without it, Dispatch keeps every edit that it could add to the document's " +
		"text, if the stored updates still give a document that Dispatch can read and store. If not, it uses the " +
		"latest saved version, and later edits are gone. The report's source says which: stored_updates, " +
		"saved_version or markdown. Supplied " +
		"Markdown that changes the document creates its next immutable version and an artifact.version event. " +
		"It also moves any open approval request to that version, where the request waits on its agent. " +
		"Dispatch commits these changes in one transaction.\n\n" +
		"While a deploy runs a process of another build, a rebuild gives 409 DOCUMENT_LIVE: ask again after the " +
		"deploy. An element that only a newer build knows gives 409 DOC_NEWER_CONTENT, where the stored updates " +
		"hold it, or where the latest saved version holds it and the rebuild starts from that version or from " +
		"supplied Markdown. The document can be rebuilt once a build that knows the element serves again.\n\n" +
		"Supplied Markdown for a closed issue gives 409 ISSUE_CLOSED. Supplied Markdown is subject to a new " +
		"document's Markdown byte and weighted element limits. If it exceeds them, Dispatch gives 413 " +
		"CAP_EXCEEDED. " +
		core.RouteDescriptionNumbers.Sprintf("Dispatch allows at most %d weighted elements in the supplied and stored Markdown. The stored Markdown can be at most %d MiB. ",
			pmdoc.MaxDocumentElements, pmdoc.MaxDocumentBytes>>20) +
		"An invalid ci_check or ci_repo gives 400 INVALID_CI_CHECK. The latest saved version is not " +
		"subject to new-document size or element limits. From supplied Markdown or the latest saved version, more than " +
		core.RouteDescriptionNumbers.Sprintf("%d", docs.MaxUpdateItems()) + " items in one " +
		"update gives 413 CAP_EXCEEDED with the item count.\n\n" +
		"A refusal or failed rebuild leaves the document unchanged. The report's source_version identifies " +
		"the latest saved version or the new version created from the supplied Markdown. A document rebuilt from " +
		"its stored edits gets its version at its next settlement, so source_version names the latest version " +
		"saved before the rebuild.\n\n" +
		"Dispatch refuses supplied Markdown for the plan document of an issue that has a plan task. Only the plan " +
		"holder's current architect, on its own proven session in the holding team's project, can pass the plan-writer " +
		"check for supplied Markdown, and this route needs the person scope, which such a credential does not hold. The " +
		"plan document is the document in the plan role, or the document of the issue's newest plan. " +
		core.PlanDocumentChecksText + " A rebuild without supplied Markdown skips the plan-document authority checks.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).rebuildArtifact(arg0, arg1)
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
