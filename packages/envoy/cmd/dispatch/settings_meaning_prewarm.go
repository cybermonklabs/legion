package main

import (
	"fmt"
	"math"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
)

const meaningPagesWarmBytesSetting = "DISPATCH_MEANING_PAGES_WARM_BYTES"

var _ = declareSettingGroup(settingGroup{
	Order: 109,
	Settings: []setting{
		{Name: "DISPATCH_MEANING_PREWARM_SCOPE", Default: "`rerank`", Required: "no",
			Description: "Which pages of a search by meaning are kept in the memory of the database's machine. Once the `meaning_vectors` fill is done and every graph is recorded warm, one process of all that have an embedder and whose roles include `worker` reads them, and reads them again in every 15 minutes, whatever `DISPATCH_MEANING_VECTOR_ARMS` says. `graphs` keeps the graphs, rows and keys of `meaning_vectors` and the keys of the tables that hold the items. `rerank` also keeps the full vectors, of which each search reads thousands of pages. They go into the operating system's page cache and not into shared buffers, at 80 MB a second at most. Before that, each such process reads the graphs that are not recorded warm, as after a start of the database, into shared buffers, with the rows and keys beside them and without the full vectors, and logs `dispatch: meaning vector prewarm session read` once per session at the end of each pass. " +
				"A changed scope counts from the next 15 minutes on. Each load logs `dispatch: read the pages of meaning_vectors into the memory of the database's machine`. Read at boot; any other value refuses the boot."},
		{Name: meaningPagesWarmBytesSetting, Default: "PostgreSQL's `effective_cache_size`", Required: "no",
			Integer:     &integerRule{Min: 1, Max: math.MaxInt64, Expected: "a positive whole number of bytes, such as 107374182400"},
			Description: "How many bytes of pages `DISPATCH_MEANING_PREWARM_SCOPE` keeps in the memory of the database's machine, at most, all of them together. The full vectors come last, the small projects first, so where there is no room for everything the vectors of the largest projects are left out, and the log line names in `left_out` how many bytes. Set it to the memory that the machine has left for the operating system's page cache, less what the other loads need (`DISPATCH_SEARCH_PAGES_WARM_BYTES`): with more, the pages push each other out and every load reads them from the disk again. Read at boot."},
		{Name: "DISPATCH_MEANING_PREWARM_SESSIONS", Default: "`1`", Required: "no", Integer: positiveInteger,
			Description: "How many sessions each worker process runs at once to read the meaning graphs that are not recorded warm, each on a database connection of its own, as a positive whole number. Two worker processes run twice as many sessions. Set the largest count whose combined reads across all worker processes, with the 80 MB/s of the load that keeps the pages in memory, stay within a quarter of the database disk's read IOPS and a quarter of its read throughput; one session reads about 92 MB/s. Read at boot."},
	},
})

func meaningVectorPrewarm(env settingValues, problems *settingProblems) searchkit.MeaningVectorPrewarm {
	prewarm := searchkit.DefaultMeaningVectorPrewarm
	switch value := strings.TrimSpace(env.get("DISPATCH_MEANING_PREWARM_SCOPE")); value {
	case "", "rerank":
	case "graphs":
		prewarm.Scope = searchkit.MeaningPrewarmGraphs
	default:
		problems.invalid("DISPATCH_MEANING_PREWARM_SCOPE", fmt.Errorf("DISPATCH_MEANING_PREWARM_SCOPE=%q (expected graphs or rerank)", value))
	}
	sessions, set, err := integerSetting(env, "DISPATCH_MEANING_PREWARM_SESSIONS")
	problems.invalid("DISPATCH_MEANING_PREWARM_SESSIONS", err)
	if set {
		prewarm.Sessions = int(sessions)
	}
	prewarm.Room, _, err = integerSetting(env, meaningPagesWarmBytesSetting)
	problems.invalid(meaningPagesWarmBytesSetting, err)
	return prewarm
}
