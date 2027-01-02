// Package follows declares who hears of what in Dispatch: which agents follow an issue, a document, a
// question or a comment's thread. Package usecases of internal/dispatch/api holds the handlers
// (FollowOperations).
package follows

import (
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("follows", routing.Policy{Resource: "follows", Versions: routing.OnlyV2})

// OwnerReadsTitles is the rule by which the list reads the titles of agents that it has already found
// its caller to see: each title belongs to its agent alone, and no project shows it.
const OwnerReadsTitles ownerrule.Rule = "read the titles of the agents that the caller sees"

// Pages finds the pages of the list, which is in the order of the node's kind, its id and the agent.
var Pages = resource.PagedBy(keyset.Order{
	Name: "node", Fixed: true, Columns: []keyset.Column{{Type: keyset.Text}, {Type: keyset.Text}, {Type: keyset.Text}},
})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/follows",
		Description: "Who follows a node (node=), or what an agent follows (agent=): one of the two. node is an issue's key, " +
			"or the id, whole or its first 8 characters or more, of a project document, a question or a comment; a comment " +
			"stands for its thread, and one in the thread of a question for the question. how says why the agent hears of the " +
			"node, and an agent that left is not listed. An agent that the reader may not see is in no list and not counted; " +
			"agent= answers it, and an unknown one, with an empty page. agent= lists the questions and threads that the agent " +
			"chose to follow, the questions that it wrote in, and each issue and document with an open request to end its " +
			"subscription. It leaves out the threads that the agent only wrote in, and the other issues and documents that the " +
			"agent's own program is subscribed to, which the Envoy listener alone knows: read those with node=. Rows are in the " +
			"order of node.kind, node.id and agent. 404 ISSUE_NOT_FOUND for an issue's key and 404 NOT_FOUND for an id that names " +
			"nothing or what the reader may not see; 409 ID_AMBIGUOUS for a short id that fits several things; 410 " +
			"ARTIFACT_DELETED for a deleted document, 400 ARTIFACT_LINKED for an issue's document and 400 ARTIFACT_AGENT_OWNED " +
			"for a conversation's file; 409 THREAD_ROOTLESS for a thread that reaches no first comment; 503 ENVOY_UNAVAILABLE or " +
			"ENVOY_REFILLING for an issue or a document while the listener cannot answer; 403 ACTOR_SESSION_MISMATCH where " +
			"session= names another agent than the credential proves.",
	},
	Policy: routing.Policy{
		Caller:        routing.Caller{Kind: routing.CallerSignedIn},
		Sight:         routing.SightFiltered,
		OnRequestPool: true,
		OwnerRules:    []ownerrule.Rule{OwnerReadsTitles},
		Read:          routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Kind:          routing.KindCollection,
		Key:           "{node}",
		TimeFields:    []string{"since"},
		Orders:        Pages.Orders(),
		List:          resource.Bounds,
		Refusals: slices.Concat(Pages.Refusals(), commonRefusals, []apicode.Refusal{
			{Condition: apicode.ThingMissing, Code: apicode.NotFound},
		}),
	},
})

var Put = routing.Declare(Operations, routing.Operation[PutInput, PutAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/follows/{follower}/{node}",
		Description: "Set whether an agent follows a node, whose kind the body names. following and stopped for a question or a " +
			"comment's thread: a person's answers and replies there reach the agent, or reach it no longer until it writes " +
			"there or follows again; a mention still does. stopped for an issue or a project document asks the agent's own " +
			"program to end its subscription: 202 end_requested, and the request stays open until the program reports that it " +
			"did. Each other success is 200 with the follow as it stands, also where nothing changed: to stop what the agent does " +
			"not follow is a success and, for an issue or a document, writes nothing. An agent that the caller may not see is " +
			"answered as an unknown one. 404 ISSUE_, ARTIFACT_, ASK_ or COMMENT_NOT_FOUND for a node of that kind that does not " +
			"exist or that the caller may not see; 409 ID_AMBIGUOUS for a short id that fits several. 409 ASK_THREAD for a comment " +
			"in the thread of a question, which is the question's to follow; 409 NOT_AN_ISSUE_MESSAGE for a message of a direct " +
			"conversation, which nobody follows or leaves; 409 NOT_REMOVABLE where only a broader topic matches. " +
			"A limited member, or an agent of theirs, can make only an agent a follower whose login names the project of the node, " +
			"or, where that is in no project, one that they see: any other id is 400 INVALID_INPUT. " +
			"An agent acts for itself, and a person for any agent that they may see, except for a token whose person is not the " +
			"agent's (403 ACTOR_SESSION_MISMATCH). stopped for an issue or a document needs a credential that proves the agent, or " +
			"the person scope (403 OAUTH_SCOPE_REQUIRED).",
	},
	Policy: routing.Policy{
		Caller:     routing.Caller{Kind: routing.CallerSignedIn},
		Sight:      routing.SightFiltered,
		Scope:      routing.ScopeProjectInBody,
		KeptAnswer: routing.KeptNoProject,
		Kind:       routing.KindItem,
		Key:        "{node}",
		TimeFields: []string{"since"},
		Refusals: slices.Concat(commonRefusals, []apicode.Refusal{
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
			{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound},
			{Condition: apicode.AskMissing, Code: apicode.AskNotFound},
			{Condition: apicode.CommentMissing, Code: apicode.CommentNotFound},
			{Condition: apicode.CommentInAskThread, Code: apicode.AskThread},
			{Condition: apicode.CorrectionOfDirectMessage, Code: apicode.NotAnIssueMessage},
			{Condition: apicode.UnsubscribeUnproven, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.TopicNotRemovable, Code: apicode.NotRemovable},
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
		}),
	},
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusAccepted, Body: FollowAnswer{}}}},
})

var commonRefusals = []apicode.Refusal{
	{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch},
	{Condition: apicode.RefPrefixAmbiguous, Code: apicode.IDAmbiguous},
	{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
	{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted},
	{Condition: apicode.DocumentOfIssue, Code: apicode.ArtifactLinked},
	{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned},
	{Condition: apicode.ThreadWithoutRoot, Code: apicode.ThreadRootless},
	{Condition: apicode.EnvoyUnreachable, Code: apicode.EnvoyUnavailable},
	{Condition: apicode.EnvoyListRefilling, Code: apicode.EnvoyRefilling},
}

type ListInput struct {
	routing.Chain
	resource.TokenPage
	Node  string `query:"node" doc:"Lists who follows this issue, document, question or comment's thread."`
	Agent string `query:"agent" doc:"Lists what this agent follows."`
}

type ListAnswer struct{ Body dispatchwire.List[Follow] }

type PutInput struct {
	routing.Chain
	Follower string `path:"follower"`
	Node     string `path:"node"`
	Body     FollowChange
}

type PutAnswer struct {
	Status int
	Body   FollowAnswer
}

type Follow struct {
	Agent        string              `json:"agent"`
	Title        string              `json:"title" doc:"Empty for an agent without a title. agent= leaves out a title that the Envoy listener alone knows."`
	Node         FollowNode          `json:"node"`
	How          string              `json:"how" enum:"explicit,writer,document,spec,subscription" doc:"Why the agent hears of the node: explicit, it follows it; writer, it wrote in the thread; document, the thread's document credits it; spec, the issue's spec credits it, while the issue has no route and no agent claims it; subscription, its own program is subscribed to the issue or the document."`
	Since        *time.Time          `json:"since" doc:"When the agent began to follow; null where no time is stored."`
	Subscription *FollowSubscription `json:"subscription" doc:"For an issue or a document; null for a question and a thread."`
}

type FollowNode struct {
	Kind string `json:"kind" enum:"issue,artifact,ask,comment"`
	ID   string `json:"id" doc:"The issue's key, or the id of the document, the question or the thread's first comment."`
}

type FollowSubscription struct {
	Topics               []string `json:"topics" doc:"The topics of the agent's own program that match, and null where the Envoy listener is not asked (agent=)."`
	Via                  *string  `json:"via" doc:"The first topic that also matches other issues or documents; null where none does."`
	Removable            *bool    `json:"removable" doc:"Whether state stopped can end the subscription."`
	AgentState           *string  `json:"agent_state" doc:"The agent's state on Envoy; null for one that Envoy does not list."`
	LastSeen             *int64   `json:"last_seen" doc:"Milliseconds since 1970."`
	UnsubscribeRequested bool     `json:"unsubscribe_requested" doc:"Whether a request to the agent's own program to end the subscription is open."`
}

const (
	StateFollowing    = "following"
	StateStopped      = "stopped"
	StateEndRequested = "end_requested"
)

type FollowChange struct {
	Kind  string       `json:"kind" required:"true" enum:"issue,artifact,ask,comment" doc:"What {node} is: an issue by its key, or a document, a question or a comment by its id, whole or its first 8 characters or more. A comment stands for its thread."`
	State string       `json:"state" required:"true" enum:"following,stopped" doc:"following is for a question or a thread. For an issue or a document, stopped asks the agent's own program to end its subscription."`
	Actor *model.Actor `json:"actor" doc:"The session that writes, for a caller with a bearer token."`
}

type FollowAnswer struct {
	Agent string     `json:"agent"`
	Node  FollowNode `json:"node"`
	State string     `json:"state" enum:"following,stopped,end_requested" doc:"end_requested: the agent's own program is asked to end its subscription, and the request is open until the program reports it."`
	Since *time.Time `json:"since" doc:"When the agent began to follow the question or the thread, or left it; null where no time is stored, and for an issue or a document."`
}
