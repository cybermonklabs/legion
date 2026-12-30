package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-window/labels", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences},
		Sight:      core.SightOpenOnlyForAPI,
		Resource:   "labels", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "The merge window's writes of the merge-window:held label for repo (owner/name, read in lower case) on day (YYYY-MM-DD, UTC): " +
			"each write written that day, oldest first (by written_at, then as recorded). " +
			"A write gives the pull request's number, the head the window judged, its action (add or remove), " +
			"when it was written, and its outcome: written, absent (a remove of a label the pull request did not hold), failed (GitHub refused it, or it was never sent) " +
			"or unknown (it ended with no answer, a server error or an unreadable answer, so it may have landed). " +
			"The window writes the label of a repository of DISPATCH_MERGE_WINDOW_CI_GATE after each decision, to match the verdict, " +
			"sending again at the next pass each label a failed write, or one of unknown outcome, left unmatched, " +
			"and removes its own adds, those of unknown outcome included, from the open pull requests of a repository that left that setting. " +
			"A write for a pull request the caller cannot read is omitted. A repository hidden from the caller answers as an unknown repository, with an empty list. A day with no write returns an empty list. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"This route reads stored writes and makes no GitHub request.",
		Handler:  (&server{Server: s}).getMergeWindowLabels,
		Query:    mergeBotDayQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: mergeWindowLabelsV2{}},
		Refusals: mergeWindowDecisionsRefusals,
	}
})
