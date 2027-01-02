package main

import (
	"math"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

var walBytesPerSecond = &integerRule{Min: 1, Max: math.MaxInt64, Expected: "a positive whole number of bytes, such as 2097152"}

var _ = declareSettingGroup(settingGroup{
	Order: 94,
	Settings: []setting{
		{Name: "DISPATCH_SEARCH_FILL", Default: "`on`", Required: "no",
			Description: "`on` starts the keyword fill, which writes `search_text_versions`, the keyword table of each past version of the searchable text, from the event log while the server serves. After each fill pass it writes when each version stored before the upgrade ended, until every version has its end, and then runs the spec vector pass, which narrows each issue version that a later version of the same issue replaced and marks it in `search_text_versions_spec`; `off` defers all three: the process starts no fill, takes no hold, narrows nothing and writes no row of that table, no end, no cursor and no mark, and until every version has its end a search at a past time goes on looking for the newer version of each text that it finds. It logs `dispatch: the keyword fill is deferred; this process fills no keyword table` once at boot, with whether that table and its cursor each hold a row (`none`, `some`, or `unknown` with the read's error, which never stops the boot). A search at a past time reads the table only at a cut the fill has reached, so with the fill off it answers each cut up to the reach the fill stored and refuses a later one, and the present search answers alike either way. Read once at boot; any other value refuses startup."},
		{Name: "DISPATCH_TEXT_FILL_PAUSE_BACKENDS", Default: "`" + strconv.Itoa(textversions.DefaultPauseBackends) + "`", Required: "no", Integer: positiveInteger,
			Description: "Positive integer. The keyword fill and the BM25 counts fill pause between batches when at least this many other client backends of Dispatch's database are in a transaction. A running meaning graph build, a running step of the search index compaction and a running write-out of a keyword index do not count. The right number depends on the database's own load, because a fill stands still while the number is reached. Choose it high enough that a normal hour rarely reaches it, and low enough that a busy hour does. Each pause and resumption logs the count and the bound. Read once at boot; a value that is not a positive integer refuses startup."},
		{Name: "DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND", Default: "`2097152` (2 MiB)", Required: "no", Integer: walBytesPerSecond,
			Description: "The rate of the cluster's write-ahead log, as a positive whole number of bytes per second, that the keyword fill keeps to while it writes when each stored version of a text ended. It does that once for the versions stored before the release that added those ends. Other writers count too, so a busier database slows it. A new event ends a rest, so the fill still takes new events at once. Read at boot."},
	},
})
