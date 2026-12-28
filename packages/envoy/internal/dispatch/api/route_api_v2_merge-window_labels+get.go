package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-window/labels", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight:    sightOpenOnly,
		Resource: "labels", Kind: kindReport, Read: readNoHistory,
		Description: "The merge window's writes of the merge-window:held label for repo (owner/name, read in lower case) on day (YYYY-MM-DD, UTC): " +
			"each write written that day, oldest first (by written_at, then as recorded). " +
			"A write gives the pull request's number, the head the window judged, its action (add or remove), " +
			"when it was written, and its outcome: written, absent (a remove of a label the pull request did not hold), failed (GitHub refused it, or it was never sent) " +
			"or unknown (it ended with no answer, a server error or an unreadable answer, so it may have landed). " +
			"sent_at is Dispatch's process time sampled before the attempt. decided_at is the decision that sent it, with pass_id where that decision committed and its pass was recorded. " +
			"Retries from recorded decisions and cleanup attempts carry only sent_at, and older rows may omit all three fields. " +
			"The window writes the label of a repository of DISPATCH_MERGE_WINDOW_CI_GATE after each decision, to match the verdict, " +
			"sending again at the next pass each label a failed write, or one of unknown outcome, left unmatched, " +
			"and removes its own adds, those of unknown outcome included, from the open pull requests of a repository that left that setting. " +
			"A day with no write returns an empty list. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"This route reads stored writes and makes no GitHub request.",
		Handler:  s.getMergeWindowLabels,
		Query:    mergeBotDayQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: mergeWindowLabelsV2{}},
		Refusals: mergeWindowDecisionsRefusals,
	}
})
