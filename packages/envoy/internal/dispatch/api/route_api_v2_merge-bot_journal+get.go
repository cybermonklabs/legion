package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/journal", Auth: authAny, Versions: onlyV2,
		Resource: "journal", Kind: kindReport, Read: readNoHistory,
		Description: "The merge bot's merge journal for repo and UTC day: one entry per merge the bot journalled, confirmed or revoked that day, oldest journalled first. The bot journals a merge (at) before it posts merge-bot success on the member's head. staging is the staging whose tested tree the merge lands, and number and head name the pull request at its tested head. commit is the commit the merge made on the base branch, empty until the merge is confirmed (confirmed_at). stack_top is the top layer of the stack merge the pull request rode in, 0 for a pull request merged alone. failure is GitHub's refusal of the merge, empty for none. revoked_at is when merge-bot went back to failure on a head that did not merge, null otherwise. No merge that day returns an empty entries list. A Dispatch without merge bot records returns 404 FEATURE_OFF.",
		Handler:     s.getMergeBotJournal,
		Query:       mergeBotDayQuery{},
		Shape:       routeShape{Status: http.StatusOK, Response: mergeBotJournalV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals:    mergeBotDayRefusals,
	}
})
