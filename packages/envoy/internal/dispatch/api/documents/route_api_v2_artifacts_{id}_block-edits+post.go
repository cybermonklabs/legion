package documents

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Undo: goingapi.Undo{Method: http.MethodPost, Pattern: "/artifacts/{id}/block-edits", Answer: "undo"}, Row: "Edit", Words: map[string]string{"edits": "change"}, Edits: goingapi.EditBlocks, Example: "edit the second paragraph of the plan directly"},

		Method: http.MethodPost, Pattern: "/artifacts/{id}/block-edits", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Replace top-level blocks of a document by id, a bearer naming its session in actor: version is the version " +
			"the caller read, and each edit names a block and the markdown that replaces it, empty to take the block out. " +
			"It writes one version and appends artifact.version. Answers 200 with the new version, each edited block's " +
			"markdown before and after, and undo, the body that puts each block back when sent to this route. " +
			"409 PRECONDITION_FAILED for a document that stands at another version or was deleted since the read, " +
			"404 TARGET_NOT_FOUND for a block the document does not hold, 400 INVALID_INPUT for an edit that leaves " +
			"the document with no text, changes no block, names a block twice or inside another block, would also " +
			"change the blocks beside it, or writes an ask block or markdown a document does not take, or names a " +
			"delete_count above the document's, 409 EARLIER_PAGE_REFUSED for an earlier page's edit made at another " +
			"count of deletes, 409 ISSUE_CLOSED, 400 NOT_DOCUMENT, 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).editBlocks,
		Resource: "block-edits", Kind: core.KindCollectionForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: blockEditsInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: blockEditsResponse{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{DocumentWriteAdvice{}},
		},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		WritesContent: true,
		IDs:           documentkit.V2DocumentIDs(),
		// A block pointer the document would hold that breaks a rule is a value the document does not
		// take, as the rest of the markdown the edit writes is.
		Refusals: slices.DeleteFunc(core.DocumentRefusals(
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal,
			core.TargetMissingRefusal, core.DocumentPastSizeBoundRefusal, core.ValueInvalidRefusal, documentkit.DocumentPreconditionRefusal,
			apicode.Refusal{Condition: apicode.EarlierPageWrite, Code: apicode.EarlierPageRefused},
		), func(refusal apicode.Refusal) bool { return refusal == core.DocumentPointerBrokenRefusal }),
	}
})
