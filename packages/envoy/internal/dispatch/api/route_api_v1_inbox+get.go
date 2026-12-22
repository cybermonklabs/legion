package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/inbox",
	Auth:    authAny,
	Description: "List open asks on open issues and project documents the caller can read. " +
		"On closed issues, list only open asks that the project's verified Legion daemon opened. " +
		"Order by resolved issue priority (unset last), then by whose turn it is (person before agent), then by latest activity (newest first). " +
		"Filter by project with ?project= and by the person the ask waits on with ?assignee=me|unassigned|<email>." +
		" For an ask on an issue, the issue object has the issue key, title, and assignee. assignee=me uses " +
		"the caller's email. An email matches asks waiting on that person. Every project names a default " +
		"assignee, so unassigned matches no asks. An ask on an issue carries approval_gate: the root's " +
		"configured steps in order, or one line for the issue's primary document when no steps apply. " +
		"Each line has step when configured, artifact_id and the document's approval. A missing document " +
		"has null artifact_id and approval.",
	Handler:     (*server).listInbox,
	Successor:   successorIs(http.MethodGet, "/asks?state=open"),
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the asks open at the cut, on an issue open then or on a project document, that waited on the person at the cut by the same three steps. Snoozes keep no history, so the answer leaves out snoozed_until. An ask whose person is a project default that the records at the cut do not give matches no ?assignee=."},
	Shape: routeShape{
		Status: http.StatusOK, Response: []inboxAsk{}, Params: inboxQuery{},
		TaggedAtV1: "Pages read this list again on each ask event and on focus, and most reads find it as it " +
			"was: a read that names the tag of the list it holds is answered 304 with no body.",
	},
})
