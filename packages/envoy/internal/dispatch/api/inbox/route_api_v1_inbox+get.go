package inbox

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/inbox",
	Caller:  core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:   core.SightOpenOnlyForAPI,
	Description: "Open asks, ordered by the priority the ask's issue resolves to (its own, else that of the nearest issue above it that has one; none last), then by whose turn it is (the person's before the agent's), then by the latest activity, newest first; with no ?assignee= every open ask on an open issue or on a project document, of the projects the caller reads, whoever it waits on: the read filters by no caller unless ?assignee=me. ?project= and ?assignee=me|unassigned|<email> filter on the person each ask waits on, resolved as the ask is read: the person named at creation or handed to later, then the issue's assignee, then the project's default assignee (unassigned is every ask nobody waits on; an email nobody has signed in with is 400 ASSIGNEE_NOT_ALLOWED)." +
		" For an ask on an issue, the issue object has the issue key, title, and assignee. assignee=me uses " +
		"the caller's email. An email matches asks waiting on that person. Every project names a default " +
		"assignee, so unassigned matches no asks. An ask on an issue carries approval_gate: the root's " +
		"configured steps in order, or one line for the issue's primary document when no steps apply. " +
		"Each line has step when configured, artifact_id and the document's approval. A missing document " +
		"has null artifact_id and approval. kind=approval lists approval requests and kind=ask lists questions. " +
		"waiting_on=human or agent selects whose turn it is. Repeated project values include those projects, " +
		"and repeated exclude_project values remove those projects. exclude_question_prefix skips questions beginning with that literal text. " +
		"Filtering by kind, waiting_on, multiple projects, exclude_project or exclude_question_prefix leaves out approval_gate. " +
		"With view=keys, each result contains its id, owner keys, kind, revision and timestamps. A question with a document includes artifact_slug. " +
		"A question handed to another person includes asked_of_at. An approval includes its document ids, slugs when available, and requested versions. " +
		"When an approval request event matches the document versions, approval_requested_at gives its time and approval_request_seq gives its sequence in the issue or project document. " +
		"No question, options, answer or thread appears in that projection. " +
		"With confirm_empty=true, a successful read with no matching asks returns an object with status none_waiting in place of the empty list.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listInbox(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/asks?state=open"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: "At a cut the route lists the asks open at the cut, on an issue open then or on a project document, that waited on the person at the cut by the same three steps. Snoozes keep no history, so the answer leaves out snoozed_until. An ask whose person is a project default that the records at the cut do not give matches no ?assignee=."},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: []InboxAsk{}, Params: inboxQuery{},
		Views: map[string]any{"keys": []inboxAskKey{}, "empty": inboxEmpty{}},
		TaggedAtV1: "Pages read this list again on each ask event and on focus, and most reads find it as it " +
			"was: a read that names the tag of the list it holds is answered 304 with no body.",
	},
	AbsentFields: slices.Concat([]asof.AbsentField{
		{Pointer: "/*/snoozed_until", Reason: asof.ReasonNoEvent},
	}, asof.AskFields("/*"), asof.RouteReachFields("/*/thread"), asof.CommentFields("/*/thread/replies/*"), asof.DocumentFields("/*/approval_gate/*")),
})
