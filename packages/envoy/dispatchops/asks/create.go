package asks

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Create opens a question on an issue or on a document of a project, or only compares it with the questions
// that a person already answered.
var Create = routing.Declare(Operations, routing.Operation[CreateInput, CreateAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/asks",
		DefaultStatus: http.StatusCreated,
		Description: "Open a question on an issue or on a document of a project. The body names one of the two, in issue or in " +
			"artifact. A bearer names its session in actor. An approval is asked for at POST /api/v2/artifacts/{id}/approval-requests.\n\n" +
			"Answers 201 the question as GET /api/v2/asks/{id} reads it, with advice beside it. After the write, a search of the " +
			"project for what is related waits at most 5 seconds, and the advice's suggestions say what it found.\n\n" +
			"dry_run=true, in the query and nowhere else, opens nothing. It compares the question with those that a person already " +
			"answered in the project or on the issue's parent, and answers 200 within 15 seconds: outcome passed; refused, with at most " +
			"5 earlier questions in matches and the person the new one would go to in would_go_to; or not_made, with its reason. It " +
			"refuses what the create refuses, but for a quote or a mark that is not in the document, which the create alone looks for. " +
			"It keeps nothing under an Idempotency-Key. Then send the create without dry_run: " +
			"comparison names the comparison, or with force the refusal that the question goes past, and unread says that no result " +
			"was heard.\n\n" +
			"A repeat under an Idempotency-Key opens no second question and sends none again: it answers the question of the first " +
			"request as it reads now. Its write_recipients are read anew and can differ from the first answer, and its suggestions " +
			"say only that the first ones are not kept. Who may no longer read the issue or the document is refused there as for " +
			"one that is not there.\n\n" +
			"An issue or a document that is not there is refused in the same words as one that the caller may not read. " +
			"A limited member can name only themselves, the project owner, and people who wrote, acted, or were named on items the member " +
			"can read in the project. No question is opened for a person who can't read its project: where the person in asked_of can't, or " +
			"the one whom a question without asked_of would wait on, it is 400 INVALID_INPUT. A limited member's Markdown mention of anyone " +
			"outside that set does not notify them or list them in people.",
	},
	Policy: routing.Policy{
		Resource: "asks", Kind: routing.KindCollection, Key: "{id}", Versions: routing.OnlyV2,
		Caller:     routing.Caller{Kind: routing.CallerSignedIn},
		Sight:      routing.SightFiltered,
		Scope:      routing.ScopeProjectInBody,
		KeptAnswer: routing.KeptJudged,
		DryRunKey:  "dry_run",
		OwnerRules: []store.OwnerRule{store.OwnerWeighsRelatedTerms},
		Refusals: []apicode.Refusal{
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.BodyTooLarge, Code: apicode.CapExceededTooLarge},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound},
			{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted},
			{Condition: apicode.ThingMissing, Code: apicode.NotFound},
			{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed},
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.TargetMissing, Code: apicode.TargetNotFound},
			{Condition: apicode.QuoteAmbiguous, Code: apicode.TargetAmbiguous},
			{Condition: apicode.AnchorMarkMissing, Code: apicode.AnchorMissing},
			{Condition: apicode.RetiredDocumentWritten, Code: apicode.DocumentRetired},
			{Condition: apicode.RetiredDecisionsDocumentWritten, Code: apicode.DecisionsAreNodes},
			{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable},
			{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
			{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
			{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
			{Condition: apicode.ComparisonStopped, Code: apicode.ShuttingDown},
		},
	},
	Answers: routing.AnswerForm{
		Advice:      displaymodel.WriteAdvice{},
		OtherAdvice: []any{displaymodel.SuggestionsOnlyAdvice{}},
		Also:        []routing.StatusBody{{Status: http.StatusOK, Body: compare.Verdict{}}},
		Refusals:    wirekit.AnchorRefusalAnswers(),
	},
})

type CreateInput struct {
	routing.Chain
	DryRun bool   `query:"dry_run" doc:"Compare the question with those that a person already answered, answer what came of it, and open nothing."`
	Trees  string `header:"Dispatch-Trees" doc:"1 adds the display tree of each text to the answer."`
	Body   CreateAskBody
}

// CreateAskBody is a new question, its place, and what its writer says of the comparison before it.
type CreateAskBody struct {
	Issue      string             `json:"issue" doc:"The key of the issue that the question stands on. Send issue or artifact, and not both."`
	Artifact   string             `json:"artifact" doc:"The id of a document, a file or a picture of a project. For a document of an issue send the issue, and an anchor for a place in the document."`
	Question   string             `json:"question" required:"true" maxLength:"1000" doc:"At most 1,000 UTF-16 code units. Put supporting facts in the issue or in a document that it links to."`
	Options    []model.AskOption  `json:"options" maxItems:"8" doc:"The answers to choose from, each with a label of its own."`
	Multiple   bool               `json:"multiple" doc:"Several options may be chosen."`
	Urgency    string             `json:"urgency" enum:"low,med,high,blocking" doc:"med where it is left out."`
	Anchor     *model.AnchorInput `json:"anchor" doc:"The place in a document that the question quotes."`
	AskedOf    *string            `json:"asked_of" doc:"A signed-in person's email. It stays selected even if the issue's assignee changes. Without it the issue's assignee or the project's default receives the question."`
	Under      *string            `json:"under" doc:"The dispatch:// address of the node of the issue's conversation tree that the question is written under: the issue itself, or an ask, a comment, a message, a requirement or a check of the issue, a rejected requirement or check included. Only with issue, and not beside anchor."`
	After      *string            `json:"after" doc:"With under, the dispatch:// address of the node right above the question's place among the nodes right under under, or under's own address for the first place. Without it the question stands after every node that was made there before it."`
	RespondsTo *string            `json:"responds_to" doc:"The dispatch:// address of an earlier ask or comment of the issue, which this question responds to. Without under the question is written under the same node as that one. Only with issue, and not beside anchor."`
	Comparison string             `json:"comparison" doc:"The id of the comparison of this question: a UUID that the writer makes, sends with dry_run=true and then names again. With force it is the refusal that the writer was told of: the id, or its first eight hex digits. No value refuses the question."`
	Force      bool               `json:"force" doc:"Open the question past the refusal that comparison names, or past none. It is recorded and counted."`
	Unread     bool               `json:"unread" doc:"The writer heard no result of comparison, so the question counts as not compared."`
	Actor      *model.Actor       `json:"actor" doc:"The session that asks, for a caller with a bearer token."`
}

// CreateAnswer is a CreatedAskV2 with its advice at 201, and a compare.Verdict at 200.
type CreateAnswer struct {
	routing.JSONOf[CreatedAskV2]
	Status int
	Body   any
}

// CreatedAskV2 is the answer to the create of an ask on /api/v2. Comparison is how the create left the
// comparison of the question, and nil where it wrote none.
type CreatedAskV2 struct {
	displaymodel.AskCreatedV2
	Comparison *compare.Tied `json:"comparison,omitempty"`
}
