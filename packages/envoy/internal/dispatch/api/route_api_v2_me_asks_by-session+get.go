package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/asks/by-session", Auth: authAny,
		Read: readNoHistory, // Reads the open asks the Inbox lists, their newest replies and the caller's snoozes.
		Description: "The caller's counts (the person scope) of the open asks each session wrote, over the rows of " +
			"GET /api/v1/inbox, by the rule whose browser-side statement is the web app's tallyBySession and " +
			"sessionIssueKeys: {sessions}, one entry for each session that wrote at " +
			"least one ask the Inbox lists, ordered by session_id, each holding session_id, waiting_on_you (its asks " +
			"waiting on the caller, by the rule of /me/asks/waiting-count), waiting_on_agent (its asks whose turn is " +
			"the agent's, whoever they wait on and whatever the caller snoozed) and issue_keys (the distinct keys of " +
			"the issues of its asks, ascending; an ask on a project document names none). An ask a person wrote is in " +
			"no entry, and the answer holds no ask row and no text. The Agents page and a machine page read it.",
		Handler:  s.getSessionAskCounts,
		Resource: "by-session", Kind: kindReport,
		Shape: routeShape{
			Status: http.StatusOK, Response: sessionAskCountsRead{},
			TaggedAtV1: "The Agents page and a machine page read these counts again on each ask event and on focus, " +
				"and most reads find them as they were: a read that names the tag of the counts it holds is answered " +
				"304 with no body (dispatch://INFRA-8052, R1 and R2).",
		},
		OAuthScopes: routeScopeSet{model.ScopePerson},
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal},
	}
})
