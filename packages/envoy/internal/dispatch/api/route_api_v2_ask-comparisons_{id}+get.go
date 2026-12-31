package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
)

var (
	askComparisonMissingRefusal   = apicode.Refusal{Condition: apicode.AskComparisonMissing, Code: apicode.AskComparisonNotFound}
	askComparisonNoSessionRefusal = apicode.Refusal{Condition: apicode.AskComparisonWithoutSession, Code: apicode.SessionRequired}
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/ask-comparisons/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Read:  core.ReadNoHistory,
		Description: "How the comparison of a question that a session is about to ask stands (POST /api/v2/issues/{key}/ask-comparisons): " +
			"state running, clear where no earlier answer of a person's own settles the question, not_made with its reason (time, unread, " +
			"search, model, start, private or off), or repeat. A repeat has matches, one to five earlier questions that settle it, the " +
			"person's own answers first, each with its question, the chosen labels, the written answer, who gave it and when, and " +
			"other_person, true where the new question would go to somebody else, whom would_go_to names. The texts are whole, with the " +
			"credentials that they hold replaced. A question that the caller may not see, or that is open again, is left out. " +
			"Only the session that started the comparison reads it: the one that the credential proves, or else the one that session " +
			"names (400 SESSION_REQUIRED, 403 ACTOR_SESSION_MISMATCH for the session of another person). The comparison of another " +
			"session is 404 ASK_COMPARISON_NOT_FOUND, as is an id that none has, and a comparison whose question has its place on an " +
			"issue or a document that the caller no longer sees.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&server{Server: s}).askRoutes().ReadComparison(w, r)
		},
		Resource: "ask-comparisons", Kind: core.KindItemForAPI, Key: "{id}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: compare.Reading{}},
		IDs:   &core.IdRoute{Reason: "a comparison's id: a uuid that a session made, of no kind a prefix resolves"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ActingSessionMismatchRefusal, askComparisonNoSessionRefusal, askComparisonMissingRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
})
