package main

import (
	"cmp"
	"fmt"
	"math"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	meaningSlotsSetting                = "DISPATCH_MEANING_SLOTS"
	searchKeywordListSetting           = "DISPATCH_SEARCH_KEYWORD_LIST"
	searchKeywordListRestrictedSetting = "DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED"
	searchPagesWarmBytesSetting        = "DISPATCH_SEARCH_PAGES_WARM_BYTES"
	searchIndexJoinsSetting            = "DISPATCH_SEARCH_INDEX_JOINS"
	searchKeywordMeanSetting           = "DISPATCH_SEARCH_KEYWORD_MEAN"
	searchConditionStopSetting         = "DISPATCH_SEARCH_CONDITION_STOP"
)

var _ = declareSettingGroup(settingGroup{
	Order: 95,
	Settings: []setting{
		{Name: "DISPATCH_MEANING_VECTOR_ARMS", Default: "`off`", Required: "no",
			Description: "`on` finds issues and asks by meaning through `meaning_vectors`, as the search's meaning queue, once the `meaning_vectors` fill is done: each project's copies of a kind, a slice, are read exactly below the kind's bound (5,100 issue and 6,590 ask-part copies) and walked above it through the project's own graph of that kind, with sorts off so the walk is the plan, and each kind's walks are merged and read again by key for each window's full distance. A search runs the queue on its own database connection and up to 4 helper connections (1 for a search of one project), each reading the search's snapshot, beside its keyword read and under its one meaning slot; a helper waits 5 ms for its connection and otherwise stays out. A slice whose graph is built and not yet recorded warm by the prewarm is walked only within its share of the search's bound and 1 s a search in all; a slice whose graph is not built is read exactly; and a slice left out, or a reach the search could not read, marks the answer `degraded: \"meaning_partial\"` with its cause. `on` finds documents and comments as `off` does. A request with the header `Dispatch-Meaning-Vector-Arms: all` finds them through `meaning_vectors` too, for its own search and under either value: one that shares no word with the search is then found, a slice of them is read exactly below 10,000 copies, and a larger one whose graph is cold or not built is left out. Before the fill is done, `on` searches as `off` does. `off`, or unset, finds issues and asks by meaning in one statement on one connection, which walks the graph of `embeddings` of each of those kinds, and ranks documents and comments by their keyword arms and, in a search of the present, the meaning of their own windows, so one that shares no word with the search is not found. Since each of those graphs of `embeddings` holds every project's vectors, a row the reader may not read, though never answered or counted, can change which readable issues and asks are found. Any other value refuses the boot. Read once at boot, so turning it on or off rolls the server's pods, with no rebuild of the image. It turns the read side alone: the copies, a hiding write's delete of its owner's copies and its rebuild want, the owner repair, the repeat pass, the stale-copy sweep, the graph builds and the prewarm run either way, so the partitions are current and their graphs warm when the arms are turned on; turn it on once the fill is done and the graphs are built and recorded warm."},
		{Name: meaningSlotsSetting, Default: fmt.Sprintf("`%d`", core.DefaultMeaningSlots), Required: "no",
			Integer: &integerRule{Min: core.MinMeaningSlots, Max: math.MaxInt,
				Expected: fmt.Sprintf("a whole number of at least %d: related-item checks leave one slot to searches", core.MinMeaningSlots)},
			Description: fmt.Sprintf("How many meaning slots a process has, a whole number of at least %d. A search by meaning holds one slot from its embedding until its page is read, and a related-item check holds one for each of its embedding and its meaning reads. "+
				"A search that finds every slot held waits up to 2 s for one and then answers by its words alone, marked `degraded: \"embedder_unavailable\"`. "+
				"Related-item checks use at most all but one of the slots, so with a single slot none of them could search by meaning. "+
				"Searches read on the system pool, the larger part of the shared pool (`DISPATCH_POOL_SIZE_SHARED`), and the holder of a slot can have %d of its connections at once. So a process whose roles include `api` refuses to start where this setting times %[2]d is above `DISPATCH_POOL_SIZE_SHARED` less the request pool's connections (4, and fewer in a shared pool of less than 7), and less the %[3]d of the background index builds where they also include `worker`. "+
				"With this setting unset, such a process starts and logs a warning. Any other value refuses startup. Read once at boot.", core.MinMeaningSlots, searchkit.MeaningSlotConnections, store.IndexBuildConnections)},
		{Name: "DISPATCH_SEARCH_ADDED_ISSUES", Default: "`off`", Required: "no",
			Description: "`on` makes a search of the present add, directly above its highest-ranked matching document, an issue that is not itself a hit, as a row of kind `issue` that shows that document's passage, where the search includes issues, the issue meets the status, author and date filters, the query writes no phrase, exclusion or `OR`, and the search did not broaden the query; `off` adds no such row. Either way an issue that is itself a hit ranks directly above its highest-ranked matching document unless it already ranks higher. Read once at boot; any value but `on` or `off` stops the boot."},
		{Name: "DISPATCH_FILE_SEARCH", Default: "`off`", Required: "no",
			Description: "Which uploaded text files a search finds by the words in them. `off` writes no file to the search table; `uploads` writes each file whose text Dispatch reads from now on: a new file, a new version, and an older file whose text it has not read yet. That holds from the moment every live process runs with it, and a file uploaded before that moment can stay out until `all`. `all` also writes, at most 250,000 bytes of text a second in the background, every text file that the search table lacks, once every live process serves the same build. Dispatch reads and stores the text of files at every value, so `all` later brings in the files that `off` and `uploads` left out. A search reads the first 64 KiB of a file, and at `uploads` and `all` its answer says so, so give the processes that answer searches the same value. A lower value stops the writes that it leaves out, and files already in the search table can stay there. A server at `off` still shows none of them in a search. Read once at boot; any value but `off`, `uploads` or `all` stops the boot."},
		{Name: searchKeywordListSetting, Default: "`kinds`", Required: "no",
			Description: fmt.Sprintf("Which keyword list a search of the present ranks. `one` makes one list over every kind that the search asks for: the best %[1]d items that the reader may read, or the best %[2]d of each kind where the search names some of the five kinds, each by its exact score, and of equal scores the newest first. Where the search has a condition or a filter, where its projects hold fewer than %[3]d items, or where a restricted member's search names no project (`DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED`), each kind first gives its best %[2]d by the kind's own word statistics, and the list is made of those, so it then holds at most %[2]d of a kind. `kinds` makes a list of the best %[2]d of each kind and gives the exact score to the best %[4]d of each. "+
				"With `one`, a server that ranks without pg_textsearch, and one whose index over every kind is missing or still being built, reads as with `kinds`. One whose fill of `search_items_bm25_terms` is not done, or whose table `search_items_unwritten` is missing, makes the lists of `kinds` too, but still chooses its index by the number of items in the projects that the reader may read. To turn `one` on, set it for the `worker` role first, and for the other roles once that worker's first pass has written the keyword indexes out; to turn it off, set the `worker` role last. Only a worker with `one` writes them out often, at %[5]d saved items (%[7]d with `DISPATCH_SEARCH_INDEX_JOINS=steps`) or after ten minutes, and one with `kinds` does so at %[6]d. Beside such a worker the one list can score a row too low and miss it, such as one that a key fill moved, and it scores about %[6]d saved rows one by one, or many more while one transaction on the database stays open. Read once at boot; any other value stops the boot.",
				searchkit.SearchKeywordListRows, contracts.SearchKindDepth, searchkit.SearchKeywordListWideRows, searchkit.SearchBM25RescoreDepth, store.SearchItemsUnwrittenDueBetweenSteps, store.SearchItemsUnwrittenKept, store.SearchItemsUnwrittenDue)},
		{Name: searchKeywordListRestrictedSetting, Default: "`kinds`", Required: "no",
			Description: "Which keyword list Dispatch ranks for one kind of search, where `DISPATCH_SEARCH_KEYWORD_LIST` is `one`: the search of a restricted member that names no project. A restricted member is a person whose member kind is `restricted`: they see only the projects that they own and those whose access list names them or one of their groups, and no other project, not even a public one. `kinds` keeps for that search the lists of `DISPATCH_SEARCH_KEYWORD_LIST=kinds`, `one` gives it the one list. " +
				"A restricted member who names projects gets the one list like everybody else, and so does everybody who is not a restricted member, also where some project is private to others. So no project that is added or made private changes the list of anybody. Where `DISPATCH_SEARCH_KEYWORD_LIST` is `kinds`, this setting does nothing. Read once at boot; any other value stops the boot."},
		{Name: searchPagesWarmBytesSetting, Default: "PostgreSQL's `effective_cache_size`", Required: "no",
			Integer: &integerRule{Min: 1, Max: math.MaxInt64, Expected: "a positive whole number of bytes, such as 107374182400"},
			Description: "How many bytes of the pages of `search_items` are read into the memory of the database's machine after each start of the database, at most. With `DISPATCH_SEARCH_KEYWORD_LIST=one`, one process whose roles include `worker` reads them once for each start, so that the first searches with quotes do not wait for the disk: the index of the long texts, the table, the long texts and the index by words, in this order, and the one that no longer fits as far as there is room. " +
				"They go into the operating system's page cache and not into shared buffers. So set it to the memory that the machine has left for that cache, less a reserve: with more, the last pages read push out the first ones. Its log line names in `left_out` what it did not read. Where `DISPATCH_SEARCH_KEYWORD_LIST` is `kinds`, this setting does nothing. Read once at boot."},
		{Name: searchIndexJoinsSetting, Default: "`writes`", Required: "no",
			Description: "Where the `worker` role lets a keyword index of pg_textsearch join its segments. With `writes` a write to `search_items` can join some itself, and the worker writes the indexes out between the steps of its job `search index compaction`, so no write-out runs during a step. With `steps` only those steps join. Before each pass the worker then sets the option `compaction` of every keyword index that lacks it to `manual`, with one short `alter index` for each, and its job `search index write-out` writes the indexes out beside a running step. A step then starts only where enough segments of one size wait, and gives the old pages of a large join back in many short steps. " +
				"Set it for every worker at once: one with `writes` beside one with `steps` makes more joins than either needs, and no wrong one. Back at `writes` the option stays on the indexes, and the worker's steps make every join. To take it off, run `alter index <name> reset (compaction)` for each. A `REINDEX`, a repack or a restore of an index that has the option leaves it in many segments, so take it off before one, after `writes` is set for every worker or while the lease `search-index-compaction` is held by hand: a worker with `steps` sets it again within seconds. `steps` is meant only with `DISPATCH_SEARCH_KEYWORD_LIST=one`. Read once at boot; any other value stops the boot."},
		{Name: searchKeywordMeanSetting, Default: "`index`", Required: "no",
			Description: "Which mean length of a text orders the one keyword list, where `DISPATCH_SEARCH_KEYWORD_LIST` is `one`. A word weighs less in a text that is longer than the mean. `index` takes the mean that the keyword index keeps: it also counts texts that are deleted or changed, until the index joins its segments, so it can grow to several times the true one, and long texts then rank too high. `live` takes the mean of the texts that exist, without uploaded files, which a worker with `live` counts about once a minute. It changes the order of the list and never which items are in it, nor the total. Without a count of the last hour, `live` orders as `index`. " +
				"To turn `live` on, set it for the `worker` role first; to turn it off, set that role last. Where `DISPATCH_SEARCH_KEYWORD_LIST` is `kinds`, this setting does nothing for a search. Read once at boot; any other value stops the boot."},
		{Name: searchConditionStopSetting, Default: "`on`", Required: "no",
			Description: fmt.Sprintf("Whether a search of the present with quotes, an `OR` or an excluded word stops looking for the items that meet its condition once it has found enough of them for its total, where `DISPATCH_SEARCH_KEYWORD_LIST` is `one`. `on` tests one kind after the other, issues first and documents last: each kind up to %d items that the reader may read, and the documents only until all kinds together have that many. The kinds that it has tested to their end give their items to the list, and each other kind is read in the order of its score until it has its best %d. `off` looks for up to 20,000 items that meet the condition, of every kind, before it ranks any. "+
				"Both values find the same items in the same order with the same total, which is exact up to %d and `total_capped` above. `on` is faster for a phrase that many items hold. Read once at boot; any value but `on` or `off` stops the boot.", contracts.SearchTotalCap+1, contracts.SearchKindDepth, contracts.SearchTotalCap)},
	},
})

func searchOneKeywordList(env settingValues, name string) (bool, error) {
	switch value := env.get(name); value {
	case "", "kinds":
		return false, nil
	case "one":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%q (expected one or kinds)", name, value)
	}
}

func searchIndexJoinsInSteps(env settingValues) (bool, error) {
	switch value := env.get(searchIndexJoinsSetting); value {
	case "", "writes":
		return false, nil
	case "steps":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%q (expected writes or steps)", searchIndexJoinsSetting, value)
	}
}

func searchLiveMean(env settingValues) (bool, error) {
	switch value := env.get(searchKeywordMeanSetting); value {
	case "", "index":
		return false, nil
	case "live":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%q (expected index or live)", searchKeywordMeanSetting, value)
	}
}

func checkMeaningSlotConnections(boot bootConfig, problems *settingProblems) {
	const poolSetting = "DISPATCH_POOL_SIZE_SHARED"
	if !boot.Roles.Has(roles.API) || problems.has(meaningSlotsSetting, poolSetting) {
		return
	}
	names := []string{meaningSlotsSetting}
	if boot.PoolSizes.Shared != nil {
		names = append(names, poolSetting)
	}
	requests, pool := store.SharedPartsFor(boot.Roles, boot.PoolSizes)
	beside := fmt.Sprintf("the %d of the request pool", requests)
	if boot.Roles.Has(roles.Worker) {
		beside += fmt.Sprintf(" and the %d of the background index builds", store.IndexBuildConnections)
	}
	slots := cmp.Or(boot.MeaningSlots, core.DefaultMeaningSlots)
	switch {
	case slots <= pool/searchkit.MeaningSlotConnections:
	case boot.MeaningSlots == 0:
		problems.logger.Warn("dispatch: the default meaning slots can hold more connections than the system pool has",
			"slots", slots, "connections_per_slot", searchkit.MeaningSlotConnections, "system_pool", pool)
	default:
		problems.group("invalid", fmt.Errorf("%s=%d: the holder of a slot can have %d connections at once, so %[2]d slots can hold more than the %[4]d that %[5]s leaves the system pool beside %[6]s: lower the slots, or give the system pool at least %[3]d connections for each",
			meaningSlotsSetting, slots, searchkit.MeaningSlotConnections, pool, poolSetting, beside), names...)
	}
}
