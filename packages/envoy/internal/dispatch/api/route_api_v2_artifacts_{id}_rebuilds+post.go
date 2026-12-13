package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/rebuilds", Auth: authAny, Versions: onlyV2,
		Description: "Rebuild only a document whose durable history ygo cannot load (reads of that document give " +
			"409 DOCUMENT_UNLOADABLE), which needs the person scope. A document a room holds open is 409 " +
			"DOCUMENT_LIVE and one whose history loads is 409 DOCUMENT_LOADS, whether or not it is retired. A " +
			"retired document whose history does not load takes no new text and is 409 DOCUMENT_RETIRED (or 409 " +
			"DECISIONS_ARE_NODES for an issue's retired decisions document: a decision is a `decision` block in the " +
			"spec), writing nothing. Dispatch deletes the document's updates, checkpoints and snapshots and writes " +
			"one new seed update. The optional body is {markdown}. Without it, Dispatch uses the latest saved " +
			"version. Supplied Markdown that changes the document creates its next immutable version, appends " +
			"artifact.version, and moves any open approval request to that version, where the request waits on its " +
			"agent. Dispatch commits these changes in one transaction. Supplied Markdown for a closed issue gives " +
			"409 ISSUE_CLOSED. Supplied Markdown is subject to a new document's Markdown byte and weighted element " +
			"limits: " +
			routeDescriptionNumbers.Sprintf("at most %d weighted elements in the supplied and stored Markdown and at most %d MiB of stored Markdown; ",
				pmdoc.MaxDocumentElements, pmdoc.MaxDocumentBytes>>20) +
			"exceeding either gives 413 CAP_EXCEEDED. An invalid ci_check or ci_repo gives 400 INVALID_CI_CHECK. " +
			"The latest saved version is not subject to new-document size or element limits. From either source, " +
			"more than " + routeDescriptionNumbers.Sprintf("%d", docs.MaxUpdateItems()) + " items in one update " +
			"gives 413 CAP_EXCEEDED with the item count. A refusal or failed rebuild leaves the document unchanged. " +
			"Answers 200 the report {head, removed_checkpoints, removed_snapshots, removed_updates, source_version, " +
			"validation_error}; source_version identifies the latest saved version or the new version created from " +
			"supplied Markdown. A file or image is 400 NOT_DOCUMENT; 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.rebuildArtifactV2,
		Resource: "rebuilds", Kind: kindCollection,
		Body:        requestBody{Kind: bodyJSON, Type: rebuildArtifactInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: docs.RebuildReport{}},
		OAuthScopes: v2PersonScope,
		Scope:       scopeProject, ProjectOf: projectPathArtifact,
		IDs: v2DocumentIDs(),
		// A rebuild replaces a history that does not load, so it answers no DOCUMENT_UNLOADABLE,
		// and it parses its source afresh, so no stored tree outside the schema is its refusal.
		Refusals: markdownWriteRefusals(
			undeclaredKeyRefusal, documentMissingRefusal, issueClosedRefusal, documentDeletedRefusal, artifactNotDocumentRefusal,
			documentServiceDownRefusal, documentNewerContentRefusal,
			apicode.Refusal{Condition: apicode.DocumentOpenInRoom, Code: apicode.DocumentLive},
			apicode.Refusal{Condition: apicode.DocumentHistoryLoads, Code: apicode.DocumentLoads},
		),
	}
})
