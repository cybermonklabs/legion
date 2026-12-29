package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/rebuilds", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Rebuild a document history ygo cannot load (the person scope) {markdown?}: the history is replaced " +
			"by one seed update from the markdown given, which writes a version and appends artifact.version where it " +
			"differs from the latest saved version; else from the stored updates, with every edit that Dispatch could add " +
			"to the text, where they still give a document that Dispatch can read and store; else from the latest saved " +
			"version, and later edits are gone. Answers 200 the report {head, removed_checkpoints, removed_snapshots, " +
			"removed_updates, source, source_version, validation_error}; source is stored_updates, saved_version or " +
			"markdown. A document rebuilt from its stored edits gets its version at its next settlement, so source_version " +
			"names the latest version saved before the rebuild. A document that a room holds open, or that a process of " +
			"another build may hold during a deploy, is 409 DOCUMENT_LIVE; an element that only a newer build knows is 409 " +
			"DOC_NEWER_CONTENT until a build that knows it serves again; one whose history loads 409 DOCUMENT_LOADS, markdown given to a closed issue's " +
			"document 409 ISSUE_CLOSED, a file or an image 400 NOT_DOCUMENT; 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.rebuildArtifactV2,
		Resource: "rebuilds", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: rebuildArtifactInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: docs.RebuildReport{}},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		WritesContent: true,
		IDs:           v2DocumentIDs(),
		Refusals: markdownWriteRefusals(
			undeclaredKeyRefusal, documentMissingRefusal, issueClosedRefusal, documentDeletedRefusal, artifactNotDocumentRefusal,
			documentServiceDownRefusal, documentNewerContentRefusal, earlierPageRefusedRefusal, deletedSinceReadRefusal,
			apicode.Refusal{Condition: apicode.DocumentOpenInRoom, Code: apicode.DocumentLive},
			apicode.Refusal{Condition: apicode.DocumentHistoryLoads, Code: apicode.DocumentLoads},
		),
	}
})
