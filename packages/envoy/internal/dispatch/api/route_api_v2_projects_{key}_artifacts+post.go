package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/artifacts", Auth: authAny, Versions: onlyV2,
		Description: "Upload a project document or file, which no issue holds; its events are its own. " +
			artifactUploadText + " " + artifactUploadPreconditionText + " " + artifactUploadAnswerText + " " +
			artifactUploadRefusals("") + " " +
			routeDescriptionNumbers.Sprintf("The Markdown bound is %d MiB and the file bound is %d MiB. "+
				"An upload also refuses more than %d weighted Markdown elements, naming the line that exceeds the bound. "+
				"A replacement above the stored Markdown byte or element bound is refused if it also grows that measure. "+
				"Formatting more than %[4]d items in one update is refused, naming the count. These size refusals "+
				"are 413 REQUEST_TOO_LARGE. ygo decodes at most %[4]d items per update. Deleted items remain in a "+
				"live document, so repeated uploads can reach this bound even with small text. If a replacement "+
				"would exceed it and no process may hold its room, Dispatch replaces stored history with one update. "+
				"Saved versions, block IDs, anchors and margin records remain. ",
				pmdoc.MaxDocumentBytes>>20, maxArtifactBlobSize>>20, pmdoc.MaxDocumentElements, docs.MaxUpdateItems()) +
			"If a process may hold an open room, the upload instead gives 413 REQUEST_TOO_LARGE with the cause " +
			"and next step. Close the document in all browsers and wait two minutes for an open room. " +
			"Wait two minutes if a live process did not answer or could not be asked. Wait for deployment to " +
			"finish if another build is live. Read the document again if another rebuild is in progress. " +
			"A room that starts loading after its process answered is not covered. A stale listener can hide " +
			"a live process from the count. Edits accepted before replacement closes a room do not reach storage. " +
			"A changed or new ask block needs paragraphs followed by at most one final bullet list, else " +
			"400 INVALID_ASK_BLOCK. A check block violating ci_check or ci_repo gives 400 INVALID_CI_CHECK. " +
			"A non-person replacement that removes or retypes an answered ask block gives 409 ANSWERED_ASK_KEPT " +
			"without a version. A retired document's name or slug gives 409 DOCUMENT_RETIRED and writes nothing. " +
			"A configured bucket rejecting the file gives 502 FILE_STORE_UNAVAILABLE and writes no version. " +
			"404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  s.uploadProjectArtifactV2,
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyUpload, Type: jsonArtifactUpload{}},
		// A project document has no issue state to report, so its write advice is the document
		// half alone (storeArtifact, the withRawAdvice arm).
		Shape: routeShape{
			Status: http.StatusCreated, Response: artifactUploadV2{}, Advice: documentWriteAdvice{},
			Refusals: uploadPreconditionRefusalAnswers(),
		},
		Scope: scopeProject, ProjectOf: projectPathProject,
		Replay:   replayKeptOrRecovered(s, s.replayUpload(s.replayedUploadV2)),
		Refusals: documentContentRefusals(uploadBodyRefusals(projectMissingRefusal, documentPreconditionRefusal, documentDeletedRefusal)...),
	}
})
