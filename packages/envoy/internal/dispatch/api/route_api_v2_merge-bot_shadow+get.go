package api

import (
	"net/http"
	"slices"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/shadow", Auth: authAny, Versions: onlyV2,
		Resource: "shadow", Kind: kindReport, Read: readNoHistory,
		Description: "The merge bot's print-only report for repo (owner/name) on day (YYYY-MM-DD, UTC), beside GitHub's merge-group runs. " +
			"The report includes the day's recorded groups, queue reads and outcomes of pull-request heads, oldest first. " +
			"Each group records the fixed maximum size N for its pass from DISPATCH_MERGE_BOT_GROUP_SIZES. " +
			"Runs are merge-group runs of .github/workflows/ci.yaml created on the day, oldest first, read from GitHub on every call. " +
			"Each run's members come from the first queue read that holds its merge group, on that day or a neighbouring day. " +
			"Without such a read, membership is null and unknown. Each member includes its recorded outcome. " +
			"The run shows the bot group in effect at the attempt's start. " +
			"A failed run's cause comes from the run-cause record for that run, attempt and merge-group commit, not from member outcomes. " +
			"A missing record or an unknown verdict leaves the cause unknown. " +
			"The bot verdict applies only when its proposed group exactly matches the run's ordered members and heads. Otherwise it is not_tested. " +
			"Outcomes are read through six hours after the day, for runs that end after midnight. " +
			"bot_runs lists push runs of ci.yaml on automation/merge-bot/ branches created on the day, which the bot started. " +
			"failures lists no_group, no_run, memberships_unknown, bot_ran_ci or day_not_over, or is empty when the day stands. " +
			"A malformed repo or day returns 400 INVALID_REPOSITORY or INVALID_QUERY. Missing merge bot records return 404 FEATURE_OFF. " +
			"Missing App configuration returns 503 GITHUB_APP_UNCONFIGURED. A failed or incomplete GitHub listing returns 502 GITHUB_UNREADABLE.",
		Handler:  s.getMergeBotShadow,
		Query:    mergeBotDayQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: mergeBotShadowV2{}, Also: mergeBotShadowAnswers},
		Refusals: append(slices.Clone(mergeBotDayRefusals), gitHubAppKeyMissingRefusal, gitHubReadFailedRefusal),
	}
})
