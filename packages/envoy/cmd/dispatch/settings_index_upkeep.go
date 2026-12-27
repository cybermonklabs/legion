package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

var _ = declareSettingGroup(settingGroup{
	Order: 102,
	Settings: []setting{
		{Name: "DISPATCH_INDEX_UPKEEP_TABLES", Default: "none", Required: "no",
			Description: "Comma-separated tables whose HNSW indexes the server keeps up: each `<schema>.<table>` or `<schema>.<prefix>*`, as the catalog spells them, `*` only last. On each named table the server owns `vacuum_index_cleanup`, rebuilds each HNSW index with `REINDEX INDEX CONCURRENTLY` when it is due, one after another, smallest first, then runs one `VACUUM (INDEX_CLEANUP ON, PARALLEL 0)` of the table, and starts no rebuild unless `DISPATCH_DATABASE_GAUGE` names a gauge. Every server stamps the tables its setting names once a minute; a table that no server has stamped for 10 minutes gets its option reset, so a roll that changes the setting undoes nothing. An entry that is not that shape refuses startup, naming the setting."},
		{Name: "DISPATCH_INDEX_UPKEEP_CPU_BAR", Default: fmt.Sprintf("`%g`", indexupkeep.DefaultCPUBar), Required: "no",
			Description: "The load guard's bar, a fraction above 0 and at most 1: a rebuild starts only while the instance's busy cores and the rebuild's own (one, plus one for each build worker) stay below this share of its cores. Anything else refuses startup, naming the setting."},
		{Name: "DISPATCH_INDEX_UPKEEP_BUILD_WORKERS", Default: fmt.Sprintf("`%d`", indexupkeep.DefaultBuildWorkers), Required: "no",
			Description: "`max_parallel_maintenance_workers` of every rebuild of a cycle: `0` (no workers, the graph built in private memory on one core) or `2` to `4`. Anything else refuses startup, naming the setting."},
		{Name: "DISPATCH_INDEX_UPKEEP_BUILD_MEMORY", Default: "`" + indexupkeep.DefaultBuildMemory + "`", Required: "no",
			Description: "`maintenance_work_mem` of every rebuild of a cycle, written as PostgreSQL writes it: a whole number and `kB`, `MB`, `GB` or `TB`, each 1024 of the one below. While `DISPATCH_INDEX_UPKEEP_BUILD_WORKERS` is above 0, a value above 44 GiB refuses startup: on the production tier (`db-custom-32-212992`) a parallel build's shared-memory segment of 47 GiB was allocated at 2 and 4 workers and one of 47.25 GiB was refused with SQLSTATE 53100, and 44 GiB keeps about 3 GiB for the instance's other shared-memory users at the same time. With 0 workers a build takes no shared-memory segment, and only PostgreSQL's own largest value, `2147483647kB`, applies."},
		{Name: "DISPATCH_INDEX_UPKEEP_DISK_FACTOR", Default: fmt.Sprintf("`%g`", indexupkeep.DefaultDiskFactor), Required: "no",
			Description: "A rebuild's need of free disk, as a multiple of the index's present size, above 1: a rebuild starts only while the instance's free disk less automatic storage increase's reserve covers it. It covers the new index (1.0), the write-ahead log its build writes (0.87 measured) and the table's growth meanwhile (0.1). No cleanup vacuum has a disk guard. Anything else refuses startup, naming the setting."},
		{Name: "DISPATCH_INDEX_UPKEEP_RESTART_WINDOW", Default: "`" + indexupkeep.DefaultRestartWindow.String() + "`", Required: "no",
			Description: "How long after a cycle's last rebuild its cleanup vacuum may wait to start before the cycle starts again from its first rebuild, since a delayed cleanup repairs more than a rebuild window costs; a positive Go duration. Anything else refuses startup, naming the setting."},
		{Name: "DISPATCH_INDEX_UPKEEP_CYCLE_DEADLINE", Default: "`" + indexupkeep.DefaultCycleDeadline.String() + "`", Required: "no",
			Description: "How long after a table's cycle became due it may run before the server logs `dispatch: index upkeep overdue` (WARN) at each pass, which the deployment's alert matches; the cycle runs on to its cleanup, and nothing is cancelled. It also bounds the rebuilds another part of the server wants (`store.WantIndexUpkeep`): from half of it the due cycle takes every turn, and before that a wanted rebuild starts only where its last recorded duration leaves the cycle's statements left, at their last recorded durations, room before it; while one of those has no recorded duration, the cycle goes first. A positive Go duration. Anything else refuses startup, naming the setting."},
		{Name: "DISPATCH_DATABASE_GAUGE_FAILING_AGE", Default: "`" + indexupkeep.DefaultFailingAge.String() + "`", Required: "no",
			Description: "How long the gauge `DISPATCH_DATABASE_GAUGE` names may go without a good reading, from its last good reading or from the first pass with that gauge, before the server logs `dispatch: database gauge failing` (WARN) at each pass, which the deployment's alert matches. A positive Go duration. Anything else refuses startup, naming the setting."},
	},
})
