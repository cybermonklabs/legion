package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/edits", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Apply a batch of quote- and block-anchored edit ops to a document" +
			", a bearer naming its session in actor: " +
			"precondition holds the batch to the tokens " +
			"the caller read. A batch without a token that removes text it does not quote is 428 PRECONDITION_REQUIRED and " +
			"writes nothing: a delete that names a block or picks a list item by its marker, a delete_row, a delete_column, a " +
			"retype of a typed block, and a replace that rewrites the typed block around its quote. Every other operation needs " +
			"no token. A batch that changed the document writes a version, named with the summary, else a snapshot, " +
			"and appends artifact.version. Answers 200 " +
			"with advice, and with the document's new token only when precondition.document carried its token: an edit " +
			"without it, or with block tokens alone, answers no token, since its caller may not have read the whole document. " +
			"409 PRECONDITION_FAILED for a precondition the document no " +
			"longer meets, 409 EDIT_LOST_TO_CONCURRENT_CHANGE for text " +
			"a concurrent change removed first, 409 TARGET_AMBIGUOUS for a quote found in several " +
			"places, 409 ISSUE_CLOSED, 400 INVALID_OP, 400 REPLACE_FIELDS for a replace that names no with or carries a " +
			"member a replace does not take, 400 FIND_CROSSES_SPAN for a find that would lose a span's text or a link, " +
			"or cut a bold or italic span on a space, 400 INSERT_DOES_NOT_FIT for an insert's markdown or a moved block " +
			"that the block holding its anchor cannot hold there, 400 NOT_DOCUMENT, 404 ARTIFACT_NOT_FOUND. " +
			editDecodeCapDescription + " Other size or decode-cap refusals return 413 REQUEST_TOO_LARGE and write nothing. " +
			"A summary with no ops names the document's current version, which the answer holds in version. " +
			"rebuild {markdown?, delete_count?} rebuilds a document history that Dispatch cannot load, as POST " +
			"/api/v2/artifacts/{id}/rebuilds does, and answers 200 that route's report. It needs the person scope (403 " +
			"OAUTH_SCOPE_REQUIRED otherwise) and ignores actor. It is 400 INVALID_INPUT when it is null, or when ops, " +
			"summary, precondition or delete_count stands beside it, 400 INVALID_MARKDOWN when its markdown is no Dispatch " +
			"document, and 409 DOCUMENT_LOADS when the history loads.",
		Handler:  (&Server{Server: s}).editArtifactV2,
		Resource: "edits", Kind: routing.KindCollection,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: editArtifactV2Input{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.EditArtifactResponseV2{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{DocumentWriteAdvice{}},
			Also:        []routing.StatusBody{{Status: http.StatusOK, Body: docs.RebuildReport{}}},
			Refusals: []routing.StatusBody{
				{Status: http.StatusConflict, Body: core.EditPreconditionError{}},
				{Status: http.StatusConflict, Body: core.EditLostError{}},
				{Status: http.StatusConflict, Body: core.AmbiguousTargetError{}},
			},
		},
		Authorities: []routing.AuthorityRule{
			{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "rebuild"}, Scopes: core.V2PersonScope},
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		WritesContent: true,
		IDs:           documentkit.V2DocumentIDs(),
		Refusals: core.DocumentWriteRefusals(core.PlanDocumentWriteRefusals(
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal, core.OwnerBusyRefusal,
			documentkit.DocumentPreconditionRefusal, core.QuoteAmbiguousRefusal, core.EditLostRefusal, core.TargetMissingRefusal, core.EarlierPageRefusedRefusal,
			core.DeletedSinceReadRefusal, core.DeleteCountNotReadRefusal, core.AskBlockRefusedRefusal, core.CiCheckRuleBrokenRefusal, core.CheckBranchesInvalidRefusal, core.DocumentPastSizeBoundRefusal,
			core.AnsweredAskKeptRefusal,
			DocumentLiveRefusal,
			core.PointerIndexOwedRefusal,
			apicode.Refusal{Condition: apicode.EditOpInvalid, Code: apicode.InvalidOp},
			apicode.Refusal{Condition: apicode.ReplaceFieldsInvalid, Code: apicode.ReplaceFields},
			apicode.Refusal{Condition: apicode.QuoteSpansBlocks, Code: apicode.TargetSpansBlocks},
			apicode.Refusal{Condition: apicode.TableRowsTooWide, Code: apicode.TableWidth},
			apicode.Refusal{Condition: apicode.FindCrossesMarkedSpan, Code: apicode.FindCrossesSpan},
			apicode.Refusal{Condition: apicode.InsertParentCannotHold, Code: apicode.InsertDoesNotFit},
			apicode.Refusal{Condition: apicode.EditPreconditionMalformed, Code: apicode.InvalidPrecondition},
			documentkit.RevisionMissingRefusal,
			apicode.Refusal{Condition: apicode.DocumentHistoryLoads, Code: apicode.DocumentLoads},
			apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			apicode.Refusal{Condition: apicode.MarkdownRefused, Code: apicode.InvalidMarkdown},
		)...),
		RefusalForm: routing.RefusalProblem,
	}
})

var editDecodeCapDescription = core.RouteDescriptionNumbers.Sprintf("A live document keeps the items its earlier versions "+
	"deleted, so an edit can leave a live state past the %d items ygo decodes in one update even with small text. When "+
	"no process may hold the document's room, Dispatch then replaces the stored history with a single update, keeps "+
	"saved versions, block IDs, anchors and margin records, and applies the edit. When a process may hold the room, or "+
	"another rebuild of the document runs, the edit is refused with the cause and the next step. An unanswered or "+
	"refused room question returns 409 DOCUMENT_LIVE and writes nothing.", docs.MaxUpdateItems())
