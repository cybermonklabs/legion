package main

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	meaningSlotsSetting   = "DISPATCH_MEANING_SLOTS"
	keywordHelpersSetting = "DISPATCH_KEYWORD_HELPER_CONNECTIONS"
	sharedPoolSetting     = "DISPATCH_POOL_SIZE_SHARED"
)

var sharedPoolFloor = store.PoolTable()[slices.IndexFunc(store.PoolTable(), func(row store.PoolRow) bool { return row.Setting == sharedPoolSetting })].Floor

var _ = declareSettingGroup(settingGroup{
	Order: 91,
	Settings: []setting{
		{Name: "DISPATCH_SEARCH_FILL", Default: "`on`", Required: "no",
			Description: "`on` starts the keyword fill, which writes `search_text_versions`, the keyword table of each past version of the searchable text, from the event log while the server serves, and after each fill pass the spec vector pass, which narrows each issue version that a later version of the same issue replaced and marks it in `search_text_versions_spec`; `off` defers both: the process starts no fill, takes no hold, narrows nothing and writes no row of that table, its cursor or its marks, and logs `dispatch: the keyword fill is deferred; this process fills no keyword table` once at boot, with whether that table and its cursor each hold a row (`none`, `some`, or `unknown` with the read's error, which never stops the boot). A search at a past time reads the table only at a cut the fill has reached, so with the fill off it answers each cut up to the reach the fill stored and refuses a later one, and the present search answers alike either way. Read once at boot; any other value refuses startup."},
		{Name: "DISPATCH_SEARCH_HEDGE_AFTER", Default: "no hedge: a meaning statement that runs out its `15s` bound is followed by one keyword read of `1s`", Required: "no",
			Description: "How long a search of the present lets its meaning statement run alone before it starts its keyword statement beside it, a Go duration below `15s`, such as `9s`: the keyword statement runs on a second database connection, under what is left of the `15s` bound on a search statement. The search answers with the meaning answer whenever it comes within the bound, and cancels the keyword read if it still runs; otherwise it answers with the keyword hits, marked `degraded: \"meaning_timeout\"`, or `503 SEARCH_TIMEOUT` where the keyword read failed or found nothing. A search whose meaning statement answers sooner runs no second statement, and a search at a past time (`as_of`) keeps its own split of the bound. Read once at boot; a value that is not a positive Go duration below `15s` refuses startup, and so does any value beside `DISPATCH_MEANING_VECTOR_ARMS=on`, whose searches already run their keyword read beside their meaning queue's helper connections." +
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
			Description: "`on` runs every meaning arm of search over `meaning_vectors` as the search's meaning queue once the `meaning_vectors` fill is done: each project's copies of a kind, a slice, are read exactly below the kind's bound (5,100 issue, 6,590 ask-part and 11,669 message-block copies; 10,000 document- or comment-block copies) and walked above it through the project's own graph of that kind, with sorts off so the walk is the plan, and each kind's walks are merged and read again by key for each window's full distance. A search runs the queue on its own database connection and up to 4 helper connections (1 for a search of one project), each reading the search's snapshot, beside its keyword read and under its one meaning slot; a helper waits 5 ms for its connection and otherwise stays out. A slice whose graph is built and not yet recorded warm by the prewarm is walked only within its share of the search's bound and 1 s a search in all; an issue, ask or message slice whose graph is not built is read exactly; a document or comment slice whose graph is cold or not built is left out; and a slice left out, or a reach the search could not read, marks the answer `degraded: \"meaning_partial\"` with its cause. Before the fill is done, `on` searches as `off` does. `off`, or unset, finds issues, asks and messages by meaning in one statement on one connection, which walks the graph of `embeddings` of each of those kinds, and ranks documents and comments by their keyword arms and, in a search of the present, the meaning of their own windows. It leaves out what `on` adds: a document or comment that shares no word with the search is not found, and since each of those graphs holds every project's vectors, a row the reader may not read, though never answered or counted, can change which readable issues, asks and messages are found. Any other value refuses the boot, and so does `on` beside `DISPATCH_SEARCH_HEDGE_AFTER`. Read once at boot, so turning it on or off rolls the server's pods, with no rebuild of the image. It turns the read side alone: the copies, a hiding write's delete of its owner's copies and its rebuild want, the owner repair, the repeat pass, the stale-copy sweep, the graph builds and the prewarm run either way, so the partitions are current and their graphs warm when the arms are turned on; turn it on once the fill is done and the graphs are built and recorded warm."},
		{Name: meaningSlotsSetting, Default: fmt.Sprintf("`%d`", api.DefaultMeaningSlots), Required: "no",
			Description: fmt.Sprintf("How many meaning slots a process has, a whole number of at least %d. A search by meaning holds one slot from its embedding until its page is read, and a related-item check holds one for each of its embedding and its meaning reads. "+
				"A search that finds every slot held waits up to 2 s for one and then answers by its words alone, marked `degraded: \"embedder_unavailable\"`. "+
				"Related-item checks use at most all but one of the slots, so with a single slot none of them could search by meaning. "+
				"The holder of a slot can have %d connections of the shared pool at once, so a process whose roles include `api` refuses to start where this setting times %[2]d is above `DISPATCH_POOL_SIZE_SHARED`. "+
				"With this setting unset, such a process starts and logs a warning. Any other value refuses startup. Read once at boot.", api.MinMeaningSlots, api.MeaningSlotConnections)},
		{Name: keywordHelpersSetting, Default: "`0`", Required: "no",
			Description: fmt.Sprintf("The most helper connections of the shared pool that the keyword reads of a process hold together, `0` or an even whole number. "+
				"Above `0`, a search of the present that ranks over the `bm25` index of every kind, and leaves none of three groups of kinds empty, runs the groups' scans as three statements at one time (issues and documents, comments and messages, asks), one on its own connection and two on helpers that read at its snapshot. "+
				"A search takes both helpers or none, so half of this number is how many searches can do so at one time; every other search runs the one statement that it runs at `0`. "+
				"The items, their order within a kind, `total` and `total_capped` stay the same, but a write between the starts of two of the statements can change the order of items of different kinds that score alike. "+
				"Under load such a search takes 20 to 25 percent more of the database's CPU time, so set it where the database has free cores. "+
				"A process whose roles include `api` refuses to start where this setting, %d connections for each of `DISPATCH_MEANING_SLOTS` and the connections that stay free for its other work are together above `DISPATCH_POOL_SIZE_SHARED`. "+
				"Those that stay free are %d without the role `worker`; with it they are %d, %d more for each `DISPATCH_MEANING_GRAPH_BUILD_CPUS` above 1, and %d more unless `DISPATCH_MIGRATE_STEP` is `on`. "+
				"Any other value refuses startup. Read once at boot.",
				api.MeaningSlotConnections, sharedPoolFloor, store.GraphBuildSharedPool(1),
				store.GraphBuildSharedPool(2)-store.GraphBuildSharedPool(1), store.DeferredMigrationSharedPool(1)-store.GraphBuildSharedPool(1))},
		{Name: "DISPATCH_SEARCH_ADDED_ISSUES", Default: "`off`", Required: "no",
			Description: "`on` makes a search of the present add, directly above its highest-ranked matching document, an issue that is not itself a hit, as a row of kind `issue` that shows that document's passage, where the search includes issues, the issue meets the status, author and date filters, the query writes no phrase, exclusion or `OR`, and the search did not broaden the query; `off` adds no such row. Either way an issue that is itself a hit ranks directly above its highest-ranked matching document unless it already ranks higher. Read once at boot; any value but `on` or `off` stops the boot."},
	},
})

func meaningSlots(env settingValues) (int, error) {
	raw := strings.TrimSpace(env.get(meaningSlotsSetting))
	if raw == "" {
		return 0, nil
	}
	slots, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || slots < api.MinMeaningSlots {
		return 0, fmt.Errorf("%s=%q (expected a whole number of at least %d: related-item checks leave one slot to searches)", meaningSlotsSetting, raw, api.MinMeaningSlots)
	}
	return slots, nil
}

func checkMeaningSlotConnections(boot bootConfig, problems *settingProblems) {
	if !boot.Roles.Has(roles.API) || problems.has(meaningSlotsSetting, sharedPoolSetting) {
		return
	}
	pool, names := defaultSharedPoolSize, []string{meaningSlotsSetting}
	if size := boot.PoolSizes.Shared; size != nil {
		pool, names = *size, append(names, sharedPoolSetting)
	}
	slots := cmp.Or(boot.MeaningSlots, api.DefaultMeaningSlots)
	switch {
	case slots <= pool/api.MeaningSlotConnections:
	case boot.MeaningSlots == 0:
		problems.logger.Warn("dispatch: the default meaning slots can hold more connections than the shared pool has",
			"slots", slots, "connections_per_slot", api.MeaningSlotConnections, "shared_pool", pool)
	default:
		problems.group("invalid", fmt.Errorf("%s=%d: the holder of a slot can have %d connections at once, so %[2]d slots can hold more than the %[4]d of %[5]s: lower the slots, or give the pool at least %[3]d connections for each",
			meaningSlotsSetting, slots, api.MeaningSlotConnections, pool, sharedPoolSetting), names...)
	}
}

func keywordHelperConnections(env settingValues) (int, error) {
	raw := strings.TrimSpace(env.get(keywordHelpersSetting))
	if raw == "" {
		return 0, nil
	}
	helpers, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || helpers%(api.KeywordSearchConnections-1) != 0 {
		return 0, fmt.Errorf("%s=%q (expected 0 or an even whole number: a search takes both of its helper connections or none)", keywordHelpersSetting, raw)
	}
	return helpers, nil
}

func checkKeywordHelperConnections(boot bootConfig, problems *settingProblems) {
	const cpusSetting, stepSetting = "DISPATCH_MEANING_GRAPH_BUILD_CPUS", "DISPATCH_MIGRATE_STEP"
	helpers := boot.KeywordHelperConnections
	if helpers == 0 || !boot.Roles.Has(roles.API) || problems.has(meaningSlotsSetting, sharedPoolSetting, cpusSetting, stepSetting) {
		return
	}
	names := []string{keywordHelpersSetting}
	if boot.MeaningSlots != 0 {
		names = append(names, meaningSlotsSetting)
	}
	pool := defaultSharedPoolSize
	if size := boot.PoolSizes.Shared; size != nil {
		pool, names = *size, append(names, sharedPoolSetting)
	}
	free := sharedPoolFloor
	if boot.Roles.Has(roles.Worker) {
		cpus := boot.MeaningGraphBuild.CPUs
		free = store.DeferredMigrationSharedPool(cpus)
		if boot.MigrateStep {
			free = store.GraphBuildSharedPool(cpus)
		}
		if cpus > 1 {
			names = append(names, cpusSetting)
		}
	}
	slots := cmp.Or(boot.MeaningSlots, api.DefaultMeaningSlots)
	held := slots * api.MeaningSlotConnections
	left := pool - held - free
	if helpers <= left {
		return
	}
	most := max(left-left%(api.KeywordSearchConnections-1), 0)
	problems.group("invalid", fmt.Errorf("%s=%d is too many for the %d connections of %s: %d meaning slots can hold %d and %d stay free for the process's other work, so set at most %d, or give the pool %d more",
		keywordHelpersSetting, helpers, pool, sharedPoolSetting, slots, held, free, most, helpers-left), names...)
}
