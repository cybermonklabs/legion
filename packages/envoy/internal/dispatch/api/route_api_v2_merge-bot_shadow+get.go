package api

import (
	"net/http"
	"slices"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/shadow", Auth: authAny, Versions: onlyV2,
		Resource: "shadow", Kind: kindReport, Read: readNoHistory,
		Description: "The merge bot's print-only day of repo (owner/name) on day (YYYY-MM-DD, UTC), beside GitHub's " +
			"merge-group runs of it: the groups the bot recorded, the day's queue reads and the outcome of each " +
			"pull-request head that ended on it, oldest first; runs, each merge-group run of .github/workflows/ci.yaml " +
			"created on the day, oldest first, read from GitHub on every call, with its members (the entries of the first " +
			"queue read that holds its merge group, read on the day or the day before or after; null where none holds " +
			"it, its membership unknown), each member's recorded outcome, the bot's group recorded last before the run, " +
			"and, for a failed run, its cause from the outcomes that name the run (known false where none does; named, " +
			"each pull request whose own failure it names with its test); outcomes are read through the six hours " +
			"after the day, for runs that end after midnight; bot_runs, each push run of ci.yaml on a branch under " +
			"automation/merge-bot/ created on the day, a CI run the bot started; and failures, each reason the day " +
			"fails as a print-only day (no_group, no_run, memberships_unknown, bot_ran_ci, day_not_over), empty where " +
			"it stands. 400 INVALID_REPOSITORY or INVALID_QUERY for a repo or day of another form, 404 FEATURE_OFF on " +
			"a Dispatch that holds no merge bot records, 503 GITHUB_APP_UNCONFIGURED where it holds no App key, and " +
			"502 GITHUB_UNREADABLE where GitHub fails a read or lists a window short of the runs it names.",
		Handler:  s.getMergeBotShadow,
		Query:    mergeBotDayQuery{},
		// FEATURE_OFF's 404, in writeError's plain body, beside the success (routeShape.Also).
		Shape:    routeShape{Status: http.StatusOK, Response: mergeBotShadowV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals: append(slices.Clone(mergeBotDayRefusals), gitHubAppKeyMissingRefusal, gitHubReadFailedRefusal),
	}
})
