package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/edits", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Apply a batch of quote- and block-anchored edit ops to a document" +
			", a bearer naming its session in actor: " +
			"precondition holds the batch to the tokens " +
			"the caller read. A batch without a token that removes text it does not quote is 428 EDIT_PRECONDITION_REQUIRED and " +
			"writes nothing: a delete that names a block or picks a list item by its marker, a delete_row, a delete_column, a " +
			"retype of a typed block, and a replace that rewrites the typed block around its quote. Every other operation needs " +
			"no token. A batch that changed the document writes a version, named with the summary, else a snapshot, " +
			"and appends artifact.version. Answers 200 " +
			"with advice, with the indexes of its lost operations in lost_ops where a concurrent change is seen to have " +
			"removed the edit only after its commit, and with the document's new token only when precondition.document " +
			"carried its token: an edit " +
			"without it, or with block tokens alone, answers no token, since its caller may not have read the whole document. " +
			"409 PRECONDITION_FAILED for a precondition the document no " +
			"longer meets, 409 EDIT_LOST_TO_CONCURRENT_CHANGE for text " +
			"a concurrent change removed first, 409 TARGET_AMBIGUOUS for a quote found in several " +
			"places, 409 ISSUE_CLOSED, 409 ANSWERED_ASK_KEPT for a batch that is not a person's own and drops or " +
			"retypes the block of an answered ask, 409 DOCUMENT_RETIRED for a retired document, 409 DECISIONS_ARE_NODES " +
			"for an issue's retired decisions document, 400 INVALID_OP, 400 REPLACE_FIELDS for a replace that names no with or carries a " +
			"member a replace does not take, 400 FIND_CROSSES_SPAN for a find that would lose a span's text or a link, " +
			"cut a bold or italic span on a space, or remove an image, a footnote reference or inline HTML that neither it " +
			"nor the new text holds, 400 INSERT_DOES_NOT_FIT for an insert's markdown or a moved block " +
			"that the block holding its anchor cannot hold there, 400 NOT_DOCUMENT, 404 ARTIFACT_NOT_FOUND. " +
			editDecodeCapDescription + " Other size or decode-cap refusals return 413 REQUEST_TOO_LARGE and write nothing.",
		Handler:  (&Server{Server: s}).editArtifactV2,
		Resource: "edits", Kind: core.KindCollectionForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: documentkit.EditArtifactInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.EditArtifactResponseV2{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{DocumentWriteAdvice{}},
			Refusals: []core.RouteAnswer{
				{Status: http.StatusConflict, Body: core.EditPreconditionError{}},
				{Status: http.StatusConflict, Body: core.EditLostError{}},
				{Status: http.StatusConflict, Body: core.AmbiguousTargetError{}},
			},
		},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		WritesContent: true,
		IDs:           documentkit.V2DocumentIDs(),
		Refusals: core.DocumentWriteRefusals(core.PlanDocumentWriteRefusals(
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal, core.OwnerBusyRefusal,
			documentkit.DocumentPreconditionRefusal, core.QuoteAmbiguousRefusal, core.EditLostRefusal, core.TargetMissingRefusal, core.EarlierPageRefusedRefusal,
			core.DeletedSinceReadRefusal, core.DeleteCountNotReadRefusal, core.AskBlockRefusedRefusal, core.CiCheckRuleBrokenRefusal, core.CheckBranchesInvalidRefusal, core.DocumentPastSizeBoundRefusal,
			core.AnsweredAskKeptRefusal,
			DocumentLiveRefusal,
			apicode.Refusal{Condition: apicode.EditOpInvalid, Code: apicode.InvalidOp},
			apicode.Refusal{Condition: apicode.ReplaceFieldsInvalid, Code: apicode.ReplaceFields},
			apicode.Refusal{Condition: apicode.QuoteSpansBlocks, Code: apicode.TargetSpansBlocks},
			apicode.Refusal{Condition: apicode.TableRowsTooWide, Code: apicode.TableWidth},
			apicode.Refusal{Condition: apicode.FindCrossesMarkedSpan, Code: apicode.FindCrossesSpan},
			apicode.Refusal{Condition: apicode.InsertParentCannotHold, Code: apicode.InsertDoesNotFit},
			apicode.Refusal{Condition: apicode.EditPreconditionMalformed, Code: apicode.InvalidPrecondition},
			apicode.Refusal{Condition: apicode.UnquotedRemovalWithoutToken, Code: apicode.EditPreconditionRequired},
		)...),
		RefusalForm: core.RefusalProblem,
	}
})

var editDecodeCapDescription = core.RouteDescriptionNumbers.Sprintf("A live document keeps the items its earlier versions "+
	"deleted, so an edit can leave a live state past the %d items ygo decodes in one update even with small text. When "+
	"no process may hold the document's room, Dispatch then replaces the stored history with a single update, keeps "+
	"saved versions, block IDs, anchors and margin records, and applies the edit. When a process may hold the room, or "+
	"another rebuild of the document runs, the edit is refused with the cause and the next step. An unanswered or "+
	"refused room question returns 409 DOCUMENT_LIVE and writes nothing.", docs.MaxUpdateItems())
