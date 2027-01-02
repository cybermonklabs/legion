package asks

import (
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// List lists the asks of every project that the caller reads.
var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/asks",
		Description: "The asks of every project, filtered; with no filter, every open ask of every project the caller reads, " +
			"whoever it waits on. state=open (the default; an open ask on an open issue or a project document), answered, " +
			"resolved or all. issue=<key> keeps the asks on that issue, and artifact=<id> those on that document: of an issue's document, " +
			"the asks of its blocks and quotes and the sources of the questions that it copied. Both are in every state where no state is given, each state " +
			"as the ask itself has it, so an open ask on a closed issue is open (404 ISSUE_NOT_FOUND and ARTIFACT_NOT_FOUND where the caller reads no such one; " +
			"a file of an agent's conversation is 400 ARTIFACT_AGENT_OWNED, and both filters in one request, or one of them with source or sort=priority, 400 INVALID_QUERY). ids=<id>,<id> keeps the asks with these whole ids, at most 100 (more are 400 INVALID_INPUT), " +
			"in the same order and states as under issue=, and leaves out an id that names no ask that the caller reads. kind=approval keeps the requests for an approval, and kind=question all other asks. project=<key>, repeatable, keeps those projects' asks. waiting_on=me (the person scope) or " +
			"<email> keeps the asks waiting on that person, resolved as each ask is read: the person named " +
			"at creation or handed to later, then the issue's assignee, then the project's default assignee (an email nobody has " +
			"signed in with is 400 ASSIGNEE_NOT_ALLOWED, and keeps no ask for a limited member), and waiting_on=none the asks no step names anybody for. " +
			"author_session=<session> keeps one session's own asks. " +
			"from and to (RFC3339) window created_at, from inclusive and to exclusive. source=<kind>:<id> (kind artifact, " +
			"ask, comment or message; id a whole uuid or a unique prefix of 8 characters or more) reads the question map of " +
			"the document that source's text belongs to: one row for each `:::ask{#id}` block the document's latest version " +
			"declares with the ask settlement made for it, question_block_id naming the block a #id in the source's text " +
			"names, of every state where no state is given; the document's id is beside the page as document, a source on " +
			"no document is 404 NOT_FOUND and a prefix two sources carry 409 ID_AMBIGUOUS (any other source is 400 " +
			"INVALID_QUERY). " + RowText + " sort=priority (the issue's priority, unset last, then whose " +
			"turn it is, the person's before the agent's, then the latest activity, newest first) or created_at (oldest " +
			"first), each reversed after a -, or, with issue= or artifact= (without them 400 INVALID_INPUT), last_activity_at: the time of the newest among the ask, " +
			"the comments in its thread, its answer and its resolution, the longest ago first, or after a - the newest first. Each ask then has last_activity_at, and author=<login or session ID> " +
			"keeps those that this person or session asked, answered, resolved or replied to (400 INVALID_INPUT in every other order). An ask whose thread gets an entry between two pages moves: " +
			"the longest ago first gives it later, or a second time, and leaves none out; the newest first has it in front of the place, so read the first page again. Without sort the list is in the order of priority, and under issue=, artifact= or ids= in that of created_at. limit 1 to 200 (default 50), and 1 to 20 (default 20) with include=thread, and offset; " +
			"in the orders of created_at and last_activity_at the answer has next, the address of the page behind its last ask, to be sent as it stands, and null on the last page (its page_token is 400 INVALID_QUERY in the order of priority); " +
			"{items, total, limit, offset, count, " +
			"waiting_on_human, waiting_on_agent, as_of}: count the rows the filters keep, as total does (under source=, " +
			"one per question block, so an ask two blocks hold counts twice), waiting_on_human and waiting_on_agent " +
			"count the rows among " +
			"them whose state is open by whose turn it is (under state=open, the open asks on open " +
			"issues and project documents; under another state, every ask of state open it keeps, one on a closed issue " +
			"among them), and as_of the database time the read was made at, or the past time that it answers. Dispatch-As-Of gives " +
			"that time too, so as_of= with the time of the first page reads the other pages of a list that a past time serves as the list stood then.",
	},
	Policy: routing.Policy{
		Resource: "asks", Kind: routing.KindCollection, Key: "{id}", Versions: routing.OnlyV2,
		OwnPage:    func(url.Values) bool { return true },
		TimeFields: []string{"created_at"}, CrossProject: true,
		Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:  routing.SightFiltered,
		Read: routing.Read{
			Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers,
			AtACut: "At a cut the list holds the asks that were open then, of one project (one project=) or of one session " +
				"(author_session=), each at its newest state event at or before the cut, with its newest reply then; include=thread gives each thread as it stood at the cut. " +
				"total, count, waiting_on_human and waiting_on_agent count the asks open then, and as_of is the cut. sort=created_at is the one order: " +
				"every other sort, the default among them, is 400 " + contracts.DispatchAsOfNotServed + ", and so are waiting_on, source, from, to, a state other than open, " +
				"and a request that names neither a project nor a session, both, or more than one project. With issue=, artifact= or ids=, and neither a project nor a session, the list holds the asks " +
				"that it names as they were then, in each state, the oldest first; sort=last_activity_at is 400 " + contracts.DispatchAsOfNotServed + ", an issue or a document made after the cut is 404, and an issue's document is 400 " + contracts.DispatchAsOfNotServed + ".",
		},
		AbsentFields: absent.AskV2Fields("/items/*"),
		Authorities: []routing.AuthorityRule{
			{Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "waiting_on"}, Value: "me", Scopes: routing.Scopes{model.ScopePerson}},
			MarkAuthority,
		},
		Refusals: []apicode.Refusal{
			queryKeyUnknown,
			{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
			{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
			actingSessionMismatch, assigneeNotSignedIn,
			{Condition: apicode.RefPrefixAmbiguous, Code: apicode.IDAmbiguous},
			documentDeleted,
			{Condition: apicode.FormNotServedAtACut, Code: apicode.AsOfNotServed},
			{Condition: apicode.QuestionSourceWithoutDocument, Code: apicode.NotFound},
			{Condition: apicode.AskListSourceMalformed, Code: apicode.InvalidQuery},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
			{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
			{Condition: apicode.OffsetBesideContinuation, Code: apicode.PageTokenOffset},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound},
			{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned},
		},
	},
	Answers: routing.AnswerForm{NoETag: "At the present its as_of is the read's statement_timestamp() (asking.Asks.List)."},
})

type ListInput struct {
	routing.Chain
	routing.PastTime
	Limit         int                         `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset        int                         `query:"offset" minimum:"0" default:"0"`
	PageToken     routing.Optional[string]    `query:"page_token"`
	State         string                      `query:"state" closedset:"ask_state_or_all"`
	Issue         string                      `query:"issue"`
	Artifact      string                      `query:"artifact"`
	IDs           []string                    `query:"ids"`
	Kind          string                      `query:"kind" enum:"approval,question"`
	Project       []string                    `query:"project,explode"`
	WaitingOn     routing.QueryFilter[string] `query:"waiting_on"`
	AuthorSession string                      `query:"author_session"`
	Author        string                      `query:"author"`
	Source        string                      `query:"source"`
	From          routing.Optional[time.Time] `query:"from"`
	To            routing.Optional[time.Time] `query:"to"`
	Include       []string                    `query:"include" enum:"thread,mark" renders:"thread"`
	Sort          string                      `query:"sort" enum:"priority,-priority,created_at,-created_at,last_activity_at,-last_activity_at" default:"priority"`
}

// Query is the page that the input names.
func (in ListInput) Query() routing.PageQuery {
	return routing.PageQuery{Limit: in.Limit, Offset: in.Offset}
}

type ListAnswer struct{ Body AskListV2 }

// AskListV2 is a page of asks, with how many wait on whom.
type AskListV2 struct {
	dispatchwire.Page[displaymodel.AskV2]
	Next           *NextPage `json:"next,omitempty" nullable:"true"`
	Count          int       `json:"count"`
	WaitingOnHuman int       `json:"waiting_on_human"`
	WaitingOnAgent int       `json:"waiting_on_agent"`
	AsOf           string    `json:"as_of"`
	Document       *string   `json:"document,omitempty"`
}

// NextPage is the address of the next page, or null on the last one. A list that is paged by an offset
// alone has no such member.
type NextPage struct{ Address *string }

// MarshalJSON writes the address or null.
func (next NextPage) MarshalJSON() ([]byte, error) { return json.Marshal(next.Address) }

// UnmarshalJSON reads what MarshalJSON writes.
func (next *NextPage) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &next.Address) }

// Schema is that of an address or null.
func (NextPage) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{
		Type: huma.TypeString, Nullable: true,
		Description: "The address of the next page, to be sent as it stands, or null on the last one. It is there where the list is in the order of created_at or of last_activity_at.",
	}
}
