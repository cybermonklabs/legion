package main

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

var _ = declareSettingGroup(settingGroup{
	Order: 91,
	Settings: []setting{
		{Name: "DISPATCH_SEARCH_FILL", Default: "`on`", Required: "no",
			Description: "`on` starts the keyword fill, which writes `search_text_versions`, the keyword table of each past version of the searchable text, from the event log while the server serves, and after each fill pass the spec vector pass, which narrows each issue version that a later version of the same issue replaced and marks it in `search_text_versions_spec`; `off` defers both: the process starts no fill, takes no hold, narrows nothing and writes no row of that table, its cursor or its marks, and logs `dispatch: the keyword fill is deferred; this process fills no keyword table` once at boot, with whether that table and its cursor each hold a row (`none`, `some`, or `unknown` with the read's error, which never stops the boot). A search at a past time reads the table only at a cut the fill has reached, so with the fill off it answers each cut up to the reach the fill stored and refuses a later one, and the present search answers alike either way. Read once at boot; any other value refuses startup."},
		{Name: "DISPATCH_TEXT_FILL_PAUSE_BACKENDS", Default: "`" + strconv.Itoa(textversions.DefaultPauseBackends) + "`", Required: "no", Integer: positiveInteger,
			Description: "Positive integer. The keyword fill and the BM25 counts fill pause between batches when at least this many other client backends of Dispatch's database are in a transaction. The default is the smallest count that at most 1 % of the one-second readings of the load-test calibration reached: `main` replaying production's write mix read 1 or more in 5.84 % of 7,020 seconds and 2 or more in 0.56 %. Each pause and resumption logs the count and the bound. Read once at boot; a value that is not a positive integer refuses startup."},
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
