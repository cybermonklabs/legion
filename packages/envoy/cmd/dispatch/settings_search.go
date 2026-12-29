package main

var _ = declareSettingGroup(settingGroup{
	Order: 910,
	Settings: []setting{
		{Name: "DISPATCH_SEARCH_HEDGE_AFTER", Default: "no hedge: a meaning statement that runs out its `15s` bound is followed by one keyword read of `1s`", Required: "no",
			Description: "How long a search of the present lets its meaning statement run alone before it starts its keyword statement beside it, a Go duration below `15s`, such as `9s`: the keyword statement runs on a second database connection, under what is left of the `15s` bound on a search statement. The search answers with the meaning answer whenever it comes within the bound, and cancels the keyword read if it still runs; otherwise it answers with the keyword hits, marked `degraded: \"meaning_timeout\"`, or `503 SEARCH_TIMEOUT` where the keyword read failed or found nothing. A search whose meaning statement answers sooner runs no second statement, and a search at a past time (`as_of`) keeps its own split of the bound. Read once at boot; a value that is not a positive Go duration below `15s` refuses startup." +
				" The keyword statement uses its own read transaction. Its `statement_timeout` is the time left of " +
				"the search statement bound. When Dispatch cancels the keyword read, pgx closes its connection. " +
				"PostgreSQL stops the backend statement when it detects that the connection closed. Dispatch waits " +
				"for PostgreSQL to end the meaning statement before it returns a keyword response. A timeout response " +
				"gives the meaning statement's bound. A past-time search reserves part of its statement budget for a " +
				"keyword read after the meaning statement. A search that starts its keyword statement before its " +
				"meaning statement ends can hold both database connections at once. A broad keyword can match many " +
				"rows. In one past production measurement, the keyword statement for `merge window` took 3.7 s. " +
				"The request log sets `search_fallback` to `keyword` when the keyword read decides the " +
				"response. It sets `keyword-cancelled` when Dispatch discards that read."},
		{Name: "DISPATCH_SEARCH_ADDED_ISSUES", Default: "`off`", Required: "no",
			Description: "`on` makes a search of the present add, directly above its highest-ranked matching document, an issue that is not itself a hit, as a row of kind `issue` that shows that document's passage, where the search includes issues, the issue meets the status, author and date filters, the query writes no phrase, exclusion or `OR`, and the search did not broaden the query; `off` adds no such row. Either way an issue that is itself a hit ranks directly above its highest-ranked matching document unless it already ranks higher. Read once at boot; any value but `on` or `off` stops the boot."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1450,
	Settings: []setting{
		{Name: "DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD", Default: "`1m`", Required: "no",
			Description: "How long a test process's suggestion outcome sweep leaves an event or a suggestion to settle, and the least time between two of its passes, in place of the minute a deployment uses for each. A positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1520,
	Settings: []setting{
		{Name: "DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", Required: "no",
			Description: "Set to `1` to have a test process's step-off boot and `envoy-dispatch migrate` read `search_items` as larger than the size up to which they build the search indexes, whatever the table's size, so they build none and the serving process builds them in the background once it serves, as on a deployment's large table. For an end-to-end test only, and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_INDEX_RETRY", Default: "`1m0s`", Required: "no",
			Description: "How long a test process's background build of the search indexes waits before it tries again after a try another session's advisory lock held off or that failed, in place of the minute a deployment waits; a positive Go duration of at most `1m0s`, so a test shortens the retry and never lengthens it. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
