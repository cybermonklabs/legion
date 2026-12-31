package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/ask-comparisons", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Start the comparison of a question that a session is about to ask on an issue with those that a person already " +
			"answered. The body is the create's (POST /api/v2/issues/{key}/asks) with id, a UUID that the caller makes, and without " +
			"comparison, force and unread. " +
			"It refuses what the create refuses, with the create's code (404 ISSUE_NOT_FOUND, 409 ISSUE_CLOSED, 400 UNDER_INPUT for an " +
			"under, after or responds_to that names no such node), except a refusal that comes from marking the anchor's quote or finding its " +
			"mark in the document, which the create alone does. It opens no ask and appends no event. Answers 201 {id, state} without waiting for the comparison: running, or not_made with the reason " +
			"private for a project that is private or off for a server that sets no model group for it (DISPATCH_ASK_COMPARE_MODEL_*). " +
			"GET /api/v2/ask-comparisons/{id} reads its result, which comes within 15 seconds. A start repeated with the same id " +
			"starts nothing again; the id of another session's comparison is 404 ASK_COMPARISON_NOT_FOUND. A caller who is no session " +
			"is 400 SESSION_REQUIRED.",
		Handler:     (&server{Server: s}).compareIssueAsk,
		GoingExempt: core.GoingWriteNoToolYet,
		Resource:    "ask-comparisons", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: askroutes.CompareAskInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: compare.Started{}, Refusals: core.AnchorRefusalAnswers()},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Refusals: core.AskOpenRefusals(
			core.IssueMissingRefusal, core.IssueClosedRefusal, core.AnchorDocumentMissingRefusal,
			core.UnderRefusal, core.AfterRefusal, core.RespondsToRefusal,
			core.ActingSessionMismatchRefusal, askComparisonNoSessionRefusal, askComparisonMissingRefusal,
		),
		RefusalForm: core.RefusalProblem,
	}
})
