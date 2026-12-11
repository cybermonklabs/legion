package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Auth: authAny, Versions: onlyV2,
		Description: "Upload an issue document or file. " + artifactUploadText + " " + artifactUploadPreconditionText +
			" " + artifactUploadRoleText + " " + artifactUploadAnswerText + " " + artifactUploadRefusals("") +
			" The write's advice rides the answer. 409 ISSUE_CLOSED for a closed issue and 404 ISSUE_NOT_FOUND for one " +
			"that does not exist, both decided before the body is stored to disk or parsed; the body is still read and " +
			"discarded before the answer, and a body past the upload's bound is answered 413 REQUEST_TOO_LARGE instead. " +
			specWriterDocumentText("an upload of its spec or Verification document, a file under the name verification.md among them,") +
			" A JSON upload takes {name, content, summary?, actor?, precondition?}. An SVG remains a file under its declared type. " +
			"An image's version mime is the type detected from its bytes, so a JPEG declared image/png stores image/jpeg. " +
			"Matching a name or slug, such as plan-md for plan.md, creates the same artifact's next version. " +
			"An issue has at most one document in each role. Later uploads keep that role on the same artifact. " +
			"The issue's verification_artifact_id and plan_artifact_id identify its Verification and Plan documents. " +
			"A reserved-slug document with no stored role remains readable, and its next upload sets the role without creating an artifact. " +
			"A standing decisions document from an older release can receive its next version without gaining a role. " +
			"Once retired, that name is 409 DECISIONS_ARE_NODES rather than DOCUMENT_RETIRED. Other retired documents refuse new text with 409 DOCUMENT_RETIRED. " +
			"Plan reviews take only the plan. Approval requests refuse it. Use POST /api/v2/artifacts/{id}/approval-requests with include_verification for joint spec/Verification approval. " +
			"GET /api/v2/issues/{key}/checks reads the Verification document's check blocks. " +
			"Other kind changes are 400 ARTIFACT_KIND_MISMATCH, naming slug, name and existing kind. Existing artifact names are not refused for their length. " +
			"A non-person replacement dropping or retyping an answered ask block is 409 ANSWERED_ASK_KEPT and writes no version. " +
			"New or changed ask blocks require paragraphs and at most one final bullet list, otherwise 400 INVALID_ASK_BLOCK. " +
			"A check breaking ci_check or ci_repo rules is 400 INVALID_CI_CHECK. " +
			routeDescriptionNumbers.Sprintf("Markdown is bounded to %d MiB and %d weighted elements, with the first excess line reported. "+
				"A replacement past the stored Markdown byte or element bound is refused only when it also grows that measure. "+
				"Formatting more than %d items in one update is 413 REQUEST_TOO_LARGE, naming the item count. ",
				pmdoc.MaxDocumentBytes>>20, pmdoc.MaxDocumentElements, docs.MaxUpdateItems()) +
			"Live history retains items deleted by older versions, so repeated small uploads can reach the update-item bound. " +
			"If no process may hold the room, Dispatch replaces oversized stored history with one update, keeping saved versions, block IDs, anchors and margin records. " +
			"Otherwise 413 REQUEST_TOO_LARGE states the cause and next step. Close the document in all browsers and wait two minutes for an open room. " +
			"Wait two minutes if a live process could not be asked or did not answer, or wait for deployment if another build is live. " +
			"If another rebuild is in progress, read the document again before uploading. A room loading after its process answered is not covered. " +
			"A stale listener can hide a live process. Edits accepted before a room's replacement close do not reach storage. " +
			"A configured bucket rejecting the file is 502 FILE_STORE_UNAVAILABLE and writes no version. " +
			"A fresh closed-issue refusal claims no key. An existing stored answer, in-flight attempt or committed recovery point instead decides replay regardless of issue status. " +
			"A successful replay still returns 201 after closure. A malformed Idempotency-Key is 400 KEY_INVALID first.",
		Handler:  s.uploadIssueArtifactV2,
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyUpload, Type: jsonArtifactUpload{}},
		// An issue document whose issue advice could not be read carries the document half
		// (storeArtifact, the withRawAdvice arm).
		Shape: routeShape{
			Status: http.StatusCreated, Response: artifactUploadV2{}, Advice: writeAdvice{},
			OtherAdvice: []any{documentWriteAdvice{}}, Refusals: uploadPreconditionRefusalAnswers(),
		},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Replay:             replayKeptOrRecovered(s, s.replayUpload(s.uploadBodyV2)),
		RefusesClosedOwner: true,
		Refusals: documentContentRefusals(
			uploadBodyRefusals(issueMissingRefusal, documentPreconditionRefusal, roleDocumentNameRefusal, specWriterNotArchitectRefusal)...,
		),
	}
})
