package asks

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Change rewords an open ask, or hands it to another person.
var Change = routing.Declare(Operations, routing.Operation[ChangeInput, ChangeAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPatch,
		Path:   "/asks/{id}",
		Description: "Change an open ask: reword it, " +
			"its author or a credential holding the person scope (another session's ask is 403 NOT_AUTHOR otherwise), a " +
			"block ask's `:::ask` block rewritten with it; or hand it to another person asked_of, the email of somebody " +
			"who has signed in (400 ASSIGNEE_NOT_ALLOWED otherwise), which needs the person scope: the ask waits on them " +
			"from now on, wherever its issue goes, and naming the assignee of its own issue empties the field instead, so the " +
			"ask follows its issue again; either way the row records who handed it on and when (asked_of_by, asked_of_at). " +
			AskedOfDescription +
			"A body naming both, or neither, is 400 INVALID_ASK. A bearer names its session in actor on a reword; a hand-on " +
			"is the person's act, recorded as the person the credential acts for, and a token the secrets broker minted " +
			"for a person's pod, which acts for its person but is not the person, is refused it, 403 PERSON_POD_TOKEN. " +
			"Answers the ask as GET /api/v2/asks/{id} reads it, with the words_revision of its words. words_revision in " +
			"the body of a reword names the revision of the words it was made over, as " +
			"GET /api/v2/issues/{key}/tree?view=conversation or the last reword answered it: where the ask has another " +
			"one now, the reword is 409 NODE_CHANGED with the ask's address in node and its words_revision now in " +
			"current_words_revision, and nothing is written. Without it the reword is written over whatever the ask " +
			"holds. A hand-on changes no words, so one that names words_revision is 400 INVALID_ASK. " +
			"An ask that is not open is 409 ASK_NOT_OPEN, an approval " +
			"request's wording 409 ASK_KIND_FIXED, an ask on a closed issue 409 ISSUE_CLOSED. 404 ASK_NOT_FOUND for an " +
			"id no ask has and, before every rule over what the stored ask holds, for an ask the caller may not read: " +
			"one of a project it does not read, or of an agent's conversation that the conversation's rule does not " +
			"let it read.",
	},
	Policy: routing.Policy{
		Resource: "asks", Kind: routing.KindItem, Key: "{id}", Versions: routing.OnlyV2,
		Caller:    routing.Caller{Kind: routing.CallerSignedIn},
		Sight:     routing.SightPath,
		Scope:     routing.ScopeProject,
		ProjectOf: routing.ProjectPathAsk,
		HidesRow:  func(id string) error { return NoAsk(id) },
		IDs:       ids,
		Authorities: append(routing.AnyoneChanges("question", "options", "multiple", "urgency", "delete_count", "words_revision"),
			routing.AuthorityRule{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "asked_of"}, Scopes: routing.Scopes{model.ScopePerson}}),
		Refusals: []apicode.Refusal{
			queryKeyUnknown,
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			askMissing,
			{Condition: apicode.NotTheAuthor, Code: apicode.NotAuthor},
			assigneeNotSignedIn,
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed},
			documentDeleted,
			{Condition: apicode.AskBlockMissing, Code: apicode.TargetNotFound},
			{Condition: apicode.BodyTooLarge, Code: apicode.CapExceededTooLarge},
			{Condition: apicode.AskInvalid, Code: apicode.InvalidAsk},
			{Condition: apicode.WordsRevisionMoved, Code: apicode.NodeChanged},
			{Condition: apicode.AskNotOpenToEdit, Code: apicode.AskNotOpen},
			{Condition: apicode.AskKindChange, Code: apicode.AskKindFixed},
			{Condition: apicode.AskBlockUnrepresentable, Code: apicode.AskBlockText},
			{Condition: apicode.PersonPodDecision, Code: apicode.PersonPodToken},
			{Condition: apicode.EarlierPageWrite, Code: apicode.EarlierPageRefused},
			{Condition: apicode.DeletedSinceRead, Code: apicode.DocumentDeletedSinceRead},
			{Condition: apicode.DeleteCountAboveDocument, Code: apicode.DeleteCountNotRead},
			{Condition: apicode.RetiredDocumentWritten, Code: apicode.DocumentRetired},
			{Condition: apicode.RetiredDecisionsDocumentWritten, Code: apicode.DecisionsAreNodes},
			{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable},
			{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
			{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
			{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
			{Condition: apicode.DocumentPointerBroken, Code: apicode.InvalidMarkdown},
		},
	},
	Body:    routing.BodyForm{WritesContent: true},
	Answers: routing.AnswerForm{Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: refusalform.WordsChangedBody{}}}},
})

type ChangeInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body EditAskV2Input
}

type ChangeAnswer struct{ Body displaymodel.AskEditV2 }

// EditAskV2Input rewords an ask, or hands it to another person. A field that is nil stays.
type EditAskV2Input struct {
	Question      *string            `json:"question"`
	Options       *[]model.AskOption `json:"options"`
	Multiple      *bool              `json:"multiple"`
	Urgency       *string            `json:"urgency" closedset:"urgency"`
	Actor         *model.Actor       `json:"actor"`
	DeleteCount   *int64             `json:"delete_count" minimum:"0" description:"For an ask held in a document's block, the document's count of deletes (the delete_count its text read answers) the reword was made at; absent is 0. A reword is refused 409 DOCUMENT_DELETED_SINCE_READ when made at a count below the document's, and 400 DELETE_COUNT_NOT_READ when it names a count above it, which no read printed. From a page of an earlier build, either is refused 409 EARLIER_PAGE_REFUSED. No refusal stores anything."`
	AskedOf       *string            `json:"asked_of"`
	WordsRevision *string            `json:"words_revision" description:"The revision of the ask's words that the reword was made over, as the conversation tree read's words_revision or the answer of the last reword gave it. A reword that names another one than the ask has now is refused 409 NODE_CHANGED and stores nothing; one that names none is written over whatever the ask holds. A hand-on takes none."`
}

// Rewords says that the input gives words of the ask.
func (in EditAskV2Input) Rewords() bool {
	return in.Question != nil || in.Options != nil || in.Multiple != nil || in.Urgency != nil
}
