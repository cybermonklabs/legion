package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/edits", Auth: authAny, Versions: onlyV2,
		Description: "Apply a batch of quote- and block-anchored edit ops to a document" +
			", a bearer naming its session in actor: " +
			"precondition holds the batch to the tokens " +
			"the caller read. A batch that changed the document writes a version, named with the summary, else a snapshot, " +
			"and appends artifact.version. Answers 200 " +
			"with advice. 409 PRECONDITION_FAILED for a precondition the document no " +
			"longer meets, 409 EDIT_LOST_TO_CONCURRENT_CHANGE for text " +
			"a concurrent change removed first, 409 TARGET_AMBIGUOUS for a quote found in several " +
			"places, 409 ISSUE_CLOSED, 400 INVALID_OP, 400 REPLACE_FIELDS for a replace that names no with or carries a " +
			"member a replace does not take, 400 FIND_CROSSES_SPAN for a find that would lose a span's text or a link, " +
			"or cut a bold or italic span on a space, 400 INSERT_DOES_NOT_FIT for an insert's markdown or a moved block " +
			"that the block holding its anchor cannot hold there, 409 CREATION_HELD for a batch that would give a document " +
			"holding no widened content its first while the creation hold holds it or cannot be read, naming the hold " +
			"in held (GET /api/v2/block-schema/creation), 400 NOT_DOCUMENT, 404 ARTIFACT_NOT_FOUND. " +
			editDecodeCapDescription + ": 413 REQUEST_TOO_LARGE, and it writes nothing.",
		Handler:  s.editArtifactV2,
		Resource: "edits", Kind: kindCollection,
		Body: requestBody{Kind: bodyJSON, Type: editArtifactInput{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: editArtifactResponse{}, Advice: writeAdvice{},
			// A document of no issue, or one whose issue advice could not be read, carries the
			// document half alone (applyEdits, the withRawAdvice arm).
			OtherAdvice: []any{documentWriteAdvice{}},
			Refusals: []routeAnswer{
				{Status: http.StatusConflict, Body: editPreconditionError{}},
				{Status: http.StatusConflict, Body: editLostError{}},
				{Status: http.StatusConflict, Body: ambiguousTargetError{}},
				creationHeldRefusalAnswer,
			},
		},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs: v2DocumentIDs(),
		Refusals: documentRefusals(
			undeclaredKeyRefusal, documentMissingRefusal, issueClosedRefusal, documentDeletedRefusal, artifactNotDocumentRefusal,
			documentPreconditionRefusal, quoteAmbiguousRefusal, editLostRefusal, targetMissingRefusal,
			askBlockRefusedRefusal, ciCheckRuleBrokenRefusal, checkBranchesInvalidRefusal, documentPastSizeBoundRefusal,
			apicode.Refusal{Condition: apicode.EditOpInvalid, Code: apicode.InvalidOp},
			apicode.Refusal{Condition: apicode.ReplaceFieldsInvalid, Code: apicode.ReplaceFields},
			apicode.Refusal{Condition: apicode.QuoteSpansBlocks, Code: apicode.TargetSpansBlocks},
			apicode.Refusal{Condition: apicode.TableRowsTooWide, Code: apicode.TableWidth},
			apicode.Refusal{Condition: apicode.FindCrossesMarkedSpan, Code: apicode.FindCrossesSpan},
			apicode.Refusal{Condition: apicode.InsertParentCannotHold, Code: apicode.InsertDoesNotFit},
			apicode.Refusal{Condition: apicode.EditPreconditionMalformed, Code: apicode.InvalidPrecondition},
			apicode.Refusal{Condition: apicode.ConditionalEditsQueued, Code: apicode.EditQueueFull},
			creationHeldRefusal,
		),
	}
})

// editDecodeCapDescription is what both versions of the edits route say of an edit past the decode
// cap, up to the code each version refuses it with.
var editDecodeCapDescription = routeDescriptionNumbers.Sprintf("A live document keeps the items its earlier versions "+
	"deleted, so an edit can leave a live state past the %d items ygo decodes in one update even with small text. When "+
	"no process may hold the document's room, Dispatch then replaces the stored history with a single update, keeps "+
	"saved versions, block IDs, anchors and margin records, and applies the edit. When a process may hold the room, or "+
	"another rebuild of the document runs, the edit is refused with the cause and the next step", docs.MaxUpdateItems())
