// Package askcounts declares the counts of the open asks that each session wrote, as one person reads
// them. Package inbox of internal/dispatch/api holds the handler (AskCountOperations) and the statement.
package askcounts

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("askcounts", routing.Policy{})

var BySession = routing.Declare(Operations, routing.Operation[BySessionInput, BySessionAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/me/asks/by-session",
		Description: "The caller's counts (the person scope) of the open asks each session wrote, over the rows of " +
			"GET /api/v1/inbox, by the rule whose browser-side statement is the web app's tallyBySession and " +
			"sessionIssueKeys: {sessions}, one entry for each session that wrote at " +
			"least one ask the Inbox lists, ordered by session_id, each holding session_id, waiting_on_you (its asks " +
			"waiting on the caller, by the rule of /me/asks/waiting-count), waiting_on_agent (its asks whose turn is " +
			"the agent's, whoever they wait on and whatever the caller snoozed) and issue_keys (the distinct keys of " +
			"the issues of its asks, ascending; an ask on a project document names none). An ask a person wrote is in " +
			"no entry, and the answer holds no ask row and no text. The Agents page and a machine page read it.",
	},
	Policy: routing.Policy{
		Resource: "by-session",
		Kind:     routing.KindReport,
		Caller:   routing.Caller{Kind: routing.CallerPerson},
		Sight:    routing.SightOpenOnly,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Refusals: resource.ListRefusals,
	},
	Answers: routing.AnswerForm{
		TaggedAtV1: "The Agents page and a machine page read these counts again on each ask event and on focus, " +
			"and most reads find them as they were: a read that names the tag of the counts it holds is answered " +
			"304 with no body.",
	},
})

type BySessionInput struct{ routing.Chain }

type BySessionAnswer struct{ Body SessionAskCountsRead }

type SessionAskCountsRead struct {
	Sessions []SessionAskCount `json:"sessions"`
}

type SessionAskCount struct {
	SessionID string `json:"session_id"`
	AskCounts
}

type AskCounts struct {
	WaitingOnYou   int      `json:"waiting_on_you"`
	WaitingOnAgent int      `json:"waiting_on_agent"`
	IssueKeys      []string `json:"issue_keys"`
}
