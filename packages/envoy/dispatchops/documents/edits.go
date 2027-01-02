package documents

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Edit is the one write of a part of a document's text.
var Edit = routing.Declare(Operations, routing.Operation[EditInput, EditAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/artifacts/{id}/edits",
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
			EditDecodeCapDescription + " Other size or decode-cap refusals return 413 REQUEST_TOO_LARGE and write nothing.",
	},
	Policy: routing.Policy{
		Caller:     routing.Caller{Kind: routing.CallerSignedIn},
		Versions:   routing.OnlyV2,
		Sight:      routing.SightPath,
		Resource:   "edits",
		Kind:       routing.KindCollection,
		Scope:      routing.ScopeProject,
		ProjectOf:  routing.ProjectPathArtifact,
		IDs:        &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
		OwnerRules: []ownerrule.Rule{store.OwnerWeighsRelatedTerms},
		Refusals: wirekit.DocumentWriteRefusals(wirekit.PlanDocumentWriteRefusals(wirekit.StaleContentRefusals(
			wirekit.DocumentMissingRefusal, wirekit.IssueClosedRefusal, wirekit.DocumentDeletedRefusal, wirekit.ArtifactNotDocumentRefusal, wirekit.OwnerBusyRefusal,
			wirekit.DocumentPreconditionRefusal, wirekit.QuoteAmbiguousRefusal, wirekit.EditLostRefusal, wirekit.TargetMissingRefusal,
			wirekit.AskBlockRefusedRefusal, wirekit.CiCheckRuleBrokenRefusal, wirekit.CheckBranchesInvalidRefusal, wirekit.DocumentPastSizeBoundRefusal,
			wirekit.AnsweredAskKeptRefusal,
			wirekit.DocumentLiveRefusal,
			wirekit.PointerIndexOwedRefusal,
			apicode.Refusal{Condition: apicode.EditOpInvalid, Code: apicode.InvalidOp},
			apicode.Refusal{Condition: apicode.ReplaceFieldsInvalid, Code: apicode.ReplaceFields},
			apicode.Refusal{Condition: apicode.QuoteSpansBlocks, Code: apicode.TargetSpansBlocks},
			apicode.Refusal{Condition: apicode.TableRowsTooWide, Code: apicode.TableWidth},
			apicode.Refusal{Condition: apicode.FindCrossesMarkedSpan, Code: apicode.FindCrossesSpan},
			apicode.Refusal{Condition: apicode.InsertParentCannotHold, Code: apicode.InsertDoesNotFit},
			apicode.Refusal{Condition: apicode.EditPreconditionMalformed, Code: apicode.InvalidPrecondition},
			wirekit.RevisionMissingRefusal,
		)...)...),
	},
	Body: routing.BodyForm{WritesContent: true},
	Answers: routing.AnswerForm{
		Advice: displaymodel.WriteAdvice{}, OtherAdvice: []any{DocumentWriteAdvice{}},
		Refusals: []routing.StatusBody{
			{Status: http.StatusConflict, Body: wirekit.EditPreconditionError{}},
			{Status: http.StatusConflict, Body: wirekit.EditLostError{}},
			{Status: http.StatusConflict, Body: wirekit.AmbiguousTargetError{}},
		},
	},
})

// EditDecodeCapDescription says, for the description of each route that edits, what an edit past ygo's decode cap does.
var EditDecodeCapDescription = wirekit.RouteDescriptionNumbers.Sprintf("A live document keeps the items its earlier versions "+
	"deleted, so an edit can leave a live state past the %d items ygo decodes in one update even with small text. When "+
	"no process may hold the document's room, Dispatch then replaces the stored history with a single update, keeps "+
	"saved versions, block IDs, anchors and margin records, and applies the edit. When a process may hold the room, or "+
	"another rebuild of the document runs, the edit is refused with the cause and the next step. An unanswered or "+
	"refused room question returns 409 DOCUMENT_LIVE and writes nothing.", docs.MaxUpdateItems())

type EditInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body EditArtifactInput
}

// EditAnswer holds an EditArtifactResponseV2, alone or with the advice of the write.
type EditAnswer struct {
	routing.JSONOf[EditArtifactResponseV2]
	Body any
}

type EditArtifactInput struct {
	Ops          []model.EditOp          `json:"ops"`
	Summary      string                  `json:"summary"`
	Precondition *model.EditPrecondition `json:"precondition"`
	Actor        *model.Actor            `json:"actor"`
	DeleteCount  *int64                  `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the batch was made at; absent is 0. A batch is refused 409 DOCUMENT_DELETED_SINCE_READ when made at a count below the document's, and 400 DELETE_COUNT_NOT_READ when it names a count above it, which no read printed. From a page of an earlier build, either is refused 409 EARLIER_PAGE_REFUSED. No refusal stores anything."`
}

// EditArtifactResponseV2 is the answer to an edit on /api/v2. The document's token lets its reader remove
// any text of the document, so only a sender that proved a read of the document gets it.
type EditArtifactResponseV2 struct {
	Applied         int                           `json:"applied"`
	Changed         bool                          `json:"changed"`
	LostOps         []int                         `json:"lost_ops"`
	Token           string                        `json:"token,omitempty" description:"The document's token after the edit. Absent unless the edit carried the document's token in precondition.document."`
	UnchangedOps    []int                         `json:"unchanged_ops"`
	Version         *model.Version                `json:"version"`
	Written         string                        `json:"written"`
	UnguardedBlocks []model.EditBlockPrecondition `json:"unguarded_blocks,omitempty"`
}

type DocumentWriteAdvice struct {
	*displaymodel.DocumentBlocks
	*displaymodel.EditBlocks
	SupersededApproval   *displaymodel.SupersededApproval   `json:"superseded_approval,omitempty"`
	MovedApprovalRequest *displaymodel.MovedApprovalRequest `json:"moved_approval_request,omitempty"`
}
