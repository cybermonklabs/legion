package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/journal", Auth: authAny, Versions: onlyV2,
		Resource: "journal", Kind: kindReport, Read: readNoHistory,
		Description: "The merge bot's merge journal for repo and UTC day: one entry per journal row the bot wrote, posted, confirmed, refused or posted the failure of that day, oldest written first. A row is one unit the bot lands: a pull request, or a GitHub stack's unit, whose layers lists each layer bottom first (one for a pull request) with its number, its head (the head its staging tested) and its commit (the squash commit its merge made on the base branch, empty until it merged). The first layer's commit has main_before as its parent, each later layer's the layer below's. id is the row's id, the same on every day's answer that lists the row. staging is the staging whose tested tree the unit lands. main_before is the commit main stood at when the bot read it before posting merge-bot success on the unit's heads. intended_at is when the bot wrote the row, before that post; posted_at when the success went out, null before; confirmed_at when every layer's merge was confirmed, null before. action is the last step the row records: merge (written, nothing posted yet), success_posted (the success went out; a confirmed merge the bot's own call answered), failure_posted (merge-bot failure went out on each layer's head that did not merge), found_done (a confirmed merge the bot found done as its own, with no answer of its own call), or drained (a row with an empty staging and no layer: drain read no standing success of the bot's). refused_kind is the kind of the row's refusal, empty for none: github_refused (GitHub refused the bot's merge call), stack_merge_failed (GitHub failed the merge of the unit's stack) or merged_outside_landing (every layer merged, but not as the bot's merge lands it, so the merge is none of the bot's); refused_reason is the refusal's words, empty for none. refused_at is when the bot recorded the refusal, and failure_posted_at when it recorded merge-bot failure posted on each head that did not merge; each is null where the row records none. A refusal or a failure recorded by a release before these fields answers null for its time, and a refusal such a release recorded after the migration that added refused_kind answers refused_kind empty beside its refused_reason. No row that day returns an empty entries list. A Dispatch without merge bot records returns 404 FEATURE_OFF.",
		Handler:     s.getMergeBotJournal,
		Query:       mergeBotDayQuery{},
		Shape:       routeShape{Status: http.StatusOK, Response: mergeBotJournalV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals:    mergeBotDayRefusals,
	}
})
