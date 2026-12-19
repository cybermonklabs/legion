package main

var _ = declareSettingGroup(settingGroup{
	Order: 91,
	Settings: []setting{
		{Name: "DISPATCH_SEARCH_FILL", Default: "`on`", Required: "no",
			Description: "`on` starts the keyword fill, which writes `search_text_versions`, the keyword table of each past version of the searchable text, from the event log while the server serves, and after each fill pass the spec vector pass, which narrows each issue version that a later version of the same issue replaced and marks it in `search_text_versions_spec`; `off` defers both: the process starts no fill, takes no hold, narrows nothing and writes no row of that table, its cursor or its marks, and logs `dispatch: the keyword fill is deferred; this process fills no keyword table` once at boot, with whether that table and its cursor each hold a row (`none`, `some`, or `unknown` with the read's error, which never stops the boot). A search at a past time reads the table only at a cut the fill has reached, so with the fill off it answers each cut up to the reach the fill stored and refuses a later one, and the present search answers alike either way. Read once at boot; any other value refuses startup."},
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
		{Name: "DISPATCH_MEANING_VECTOR_ARMS", Default: "`off`", Required: "no",
			Description: "`on` runs the document and comment meaning arms of a search of the present over `meaning_vectors`: a project with at most 10,000 copies of a kind is read exactly, a larger one through its partition's graph once the process's prewarm pass has read it into shared buffers, and a larger one whose graph is not ready is skipped, its answer marked `degraded: \"meaning_partial\"`. `off`, or unset, runs neither the arms nor the prewarm, and a search ranks documents and comments by their keyword arms and the meaning of their own windows, as before the arms. Any other value refuses the boot. Read once at boot, so turning it on or off rolls the server's pods, with no rebuild of the image. It turns the read side alone: the copies, a hiding write's delete of its owner's copies and its rebuild want, the owner repair and the stale-copy sweep run either way, so the partitions are current when the arms are turned on."},
	},
})
