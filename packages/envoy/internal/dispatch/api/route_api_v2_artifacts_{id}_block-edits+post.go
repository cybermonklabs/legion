package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/block-edits", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Replace top-level blocks of a document by id, a bearer naming its session in actor: version is the version " +
			"the caller read, and each edit names a block and the markdown that replaces it, empty to take the block out. " +
			"It writes one version and appends artifact.version. Answers 200 with the new version, each edited block's " +
			"markdown before and after, and undo, the body that puts each block back when sent to this route. " +
			"409 DOCUMENT_VERSION_MOVED for a document that stands at another version, 404 TARGET_NOT_FOUND for a block " +
			"the document does not hold, 400 INVALID_OP for an edit that leaves the document with no text, changes no block, " +
			"names a block twice or inside another block, or would also change the blocks beside it, " +
			"400 INVALID_ASK_BLOCK for an ask block in the markdown, 409 ISSUE_CLOSED, 400 NOT_DOCUMENT, 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.editBlocks,
		Resource: "block-edits", Kind: kindCollection,
		Body: requestBody{Kind: bodyJSON, Type: blockEditsInput{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: blockEditsResponse{}, Advice: writeAdvice{},
			OtherAdvice: []any{documentWriteAdvice{}},
		},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		WritesContent: true,
		IDs:           v2DocumentIDs(),
		Going:         goingapi.Declared{Undo: goingapi.Undo{Method: http.MethodPost, Pattern: "/artifacts/{id}/block-edits", Answer: "undo"}},
		Refusals: documentRefusals(
			undeclaredKeyRefusal, documentMissingRefusal, issueClosedRefusal, documentDeletedRefusal, artifactNotDocumentRefusal,
			targetMissingRefusal, deletedSinceReadRefusal, askBlockRefusedRefusal, ciCheckRuleBrokenRefusal, checkBranchesInvalidRefusal,
			documentPastSizeBoundRefusal, markdownRefusedRefusal,
			apicode.Refusal{Condition: apicode.ReadVersionPassed, Code: apicode.DocumentVersionMoved},
			apicode.Refusal{Condition: apicode.TextLeftEmpty, Code: apicode.InvalidOp},
			apicode.Refusal{Condition: apicode.AskBlockInBlockEdit, Code: apicode.InvalidAskBlock},
			apicode.Refusal{Condition: apicode.EditOpInvalid, Code: apicode.InvalidOp},
		),
	}
})
