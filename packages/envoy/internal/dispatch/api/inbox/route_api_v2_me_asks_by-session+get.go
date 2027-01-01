package inbox

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/asks/by-session", Caller: routing.Caller{Kind: routing.CallerPerson},
		Sight: routing.SightOpenOnly,
		Read:  core.ReadNoHistory,
		Description: "The caller's counts (the person scope) of the open asks each session wrote, over the rows of " +
			"GET /api/v1/inbox, by the rule whose browser-side statement is the web app's tallyBySession and " +
			"sessionIssueKeys: {sessions}, one entry for each session that wrote at " +
			"least one ask the Inbox lists, ordered by session_id, each holding session_id, waiting_on_you (its asks " +
			"waiting on the caller, by the rule of /me/asks/waiting-count), waiting_on_agent (its asks whose turn is " +
			"the agent's, whoever they wait on and whatever the caller snoozed) and issue_keys (the distinct keys of " +
			"the issues of its asks, ascending; an ask on a project document names none). An ask a person wrote is in " +
			"no entry, and the answer holds no ask row and no text. The Agents page and a machine page read it.",
		Handler:  (&Server{Server: s}).getSessionAskCounts,
		Resource: "by-session", Kind: routing.KindReport,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: sessionAskCountsRead{},
			TaggedAtV1: "The Agents page and a machine page read these counts again on each ask event and on focus, " +
				"and most reads find them as they were: a read that names the tag of the counts it holds is answered " +
				"304 with no body.",
		},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal},
	}
})
