package comments

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var Post = routing.Declare(Operations, routing.Operation[PostInput, PostAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/comments", DefaultStatus: http.StatusCreated,
		Description: "Write a comment. A new comment names whose conversation it goes into, in exactly one of issue, artifact and agent. " +
			"A reply names the comment or the question that it answers, in reply_to or ask, and none of those three: it goes where that one is. " +
			"None of the five members, and two of them, are 400 INVALID_INPUT with the name of the member that is missing or too much. " +
			"A text to an agent, and a reply in an agent's conversation, are from a person and need the person scope. " +
			"An agent that Dispatch does not know, and one that the caller may not write to, are no refusal: the text is stored and sent, " +
			"and write_recipients says known false for both. " +
			"Such a text takes no anchor, suggestion, turn, visibility, under, after and responds_to. " +
			"A session names itself in actor where its credential proves none. " +
			"The member attempt is always 400 INVALID_INPUT: POST /api/v2/deliveries/{id}/replies answers a delivery. " +
			"Answers 201 with the comment as GET /api/v2/comments gives it, with its words_revision and its deliveries. " +
			"A repeat under the same Idempotency-Key answers the comment as it stands, also after it was deleted. " +
			"404 with the code of its kind for an issue, a document, a comment or a question that does not exist or that the caller may not see, " +
			"before every rule about what it holds. 404 BLOCK_NOT_FOUND for a reply_to_block that the answered text does not have. " +
			"410 COMMENT_DELETED for a reply to a deleted comment. 409 ISSUE_CLOSED for a suggestion on a closed issue, which takes every other comment.",
	},
	Policy: routing.Policy{
		Resource:   "comments",
		Kind:       routing.KindCollection,
		Key:        "{id}",
		Versions:   routing.OnlyV2,
		Caller:     routing.Caller{Kind: routing.CallerSignedIn},
		Sight:      routing.SightFiltered,
		Scope:      routing.ScopeProjectInBody,
		Delegation: routing.DelegationComment,
		KeptAnswer: routing.KeptNoProject,
		Refusals: core.AnchorRefusals(
			core.ValueInvalidRefusal, core.ValuePastBoundRefusal, core.OwnerBusyRefusal, core.IssueClosedRefusal,
			core.RetiredDecisionsWrittenRefusal, core.AnchorBlockChangedRefusal,
			apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			apicode.Refusal{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound},
			apicode.Refusal{Condition: apicode.DocumentOfIssue, Code: apicode.ArtifactLinked},
			apicode.Refusal{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned},
			apicode.Refusal{Condition: apicode.CommentMissing, Code: apicode.CommentNotFound},
			apicode.Refusal{Condition: apicode.CommentWithdrawn, Code: apicode.CommentDeleted},
			apicode.Refusal{Condition: apicode.AskMissing, Code: apicode.AskNotFound},
			apicode.Refusal{Condition: apicode.BlockMissing, Code: apicode.BlockNotFound},
			apicode.Refusal{Condition: apicode.RevisionMoved, Code: apicode.PreconditionFailed},
			apicode.Refusal{Condition: apicode.RouteMoved, Code: apicode.RouteChanged},
			apicode.Refusal{Condition: apicode.AuthorProvedByNobody, Code: apicode.AuthorNamesNobody},
		),
	},
	Answers: routing.AnswerForm{Refusals: append(core.AnchorRefusalAnswers(), routing.StatusBody{Status: http.StatusConflict, Body: core.EditPreconditionError{}})},
})

type PostInput struct {
	routing.Chain
	Body CommentPost
}

type PostAnswer struct{ Body PostedComment }

// CommentPost is a new comment or a reply. Exactly one of Issue, Artifact, Agent, ReplyTo and Ask is set.
type CommentPost struct {
	Issue        *string            `json:"issue,omitempty" nullable:"true" doc:"The key of the issue that the comment is on."`
	Artifact     *string            `json:"artifact,omitempty" nullable:"true" doc:"The id of the project document that the comment is on."`
	Agent        *string            `json:"agent,omitempty" nullable:"true" doc:"The session id of the agent that a person writes to. The text goes to that agent alone."`
	ReplyTo      *string            `json:"reply_to,omitempty" nullable:"true" doc:"The id of the comment that this one answers."`
	Ask          *string            `json:"ask,omitempty" nullable:"true" doc:"The id of the question that the comment stands under."`
	Body         string             `json:"body,omitempty" doc:"The text, in Markdown. Only a suggestion can leave it out."`
	ReplyToBlock *string            `json:"reply_to_block,omitempty" nullable:"true" doc:"With reply_to or ask: the id of the one block of that text that the comment answers."`
	Quote        *string            `json:"quote,omitempty" nullable:"true" doc:"With reply_to_block: the words of the block that the comment answers."`
	Occurrence   *int               `json:"occurrence,omitempty" nullable:"true" doc:"With quote: which of the places in the block that hold those words, counted from 0."`
	Anchor       *posts.AnchorInput `json:"anchor,omitempty" ornull:"true" doc:"The words of a document that the comment is about."`
	Suggestion   *struct {
		ReplaceWith string `json:"replace_with"`
	} `json:"suggestion,omitempty" ornull:"true" doc:"With anchor: the text that the comment proposes in place of the words."`
	Mentions []struct {
		Target string `json:"target" required:"true"`
	} `json:"mentions,omitempty" nullable:"true" doc:"Whom the comment is sent to: session:<id>, role:<name> or person:<login>. Not with agent, and not with a reply in an agent's conversation: such a text goes to that agent alone."`
	Delivery      *string      `json:"delivery,omitempty" nullable:"true" doc:"How an agent gets the text: btw, aside or steer."`
	Urgency       *string      `json:"urgency,omitempty" nullable:"true" closedset:"urgency" doc:"How much the text presses. Only a text that is sent takes it: with agent, or with mentions."`
	ConnectedOnly bool         `json:"connected_only,omitempty" doc:"With agent, or with a reply in an agent's conversation: send the text only while the agent is connected."`
	Turn          *string      `json:"turn,omitempty" nullable:"true" doc:"With ask: whom the question waits on after an agent's comment, human or agent."`
	Visibility    string       `json:"visibility,omitempty" enum:"project,author" doc:"Who reads the comment: everybody who reads its issue or document, or its writer alone. Not with agent."`
	Under         *string      `json:"under,omitempty" nullable:"true" doc:"With issue: the dispatch:// address of the node of the issue's conversation tree that the comment is written under: the issue itself, a requirement or a check of it, a question or a comment."`
	After         *string      `json:"after,omitempty" nullable:"true" doc:"With under: the dispatch:// address of the node right above the comment's place, or the one in under for the first place. Without it the comment stands last."`
	RespondsTo    *string      `json:"responds_to,omitempty" nullable:"true" doc:"With issue: the dispatch:// address of an earlier question or comment beside which the comment stands, as a response to it."`
	Actor         *model.Actor `json:"actor,omitempty" ornull:"true" doc:"The session that writes, where the credential proves none."`
}

// PostedComment is the comment that a request wrote, with what its writer hears beside it.
type PostedComment struct {
	displaymodel.CommentItem
	WriterHears
}

// WriterHears is what the answer to a comment's post says beside the comment.
type WriterHears struct {
	AskWaitingOn string                    `json:"ask_waiting_on,omitempty" doc:"Whom the question waits on since this comment, human or agent. Left out of a comment that stands under no open question."`
	People       []string                  `json:"people,omitempty" doc:"The people whom the comment names and who hear of it."`
	JoinedThread string                    `json:"joined_thread,omitempty" doc:"The first comment of the thread that the calling session follows since this comment. Left out where it followed the thread before, under a question and for a person."`
	Under        string                    `json:"under,omitempty" doc:"The dispatch:// address of the node that the comment stands under. Left out where the request names none, and where that node is a question or a comment, which the comment then answers."`
	Advice       *displaymodel.WriteAdvice `json:"advice,omitempty"`
}
