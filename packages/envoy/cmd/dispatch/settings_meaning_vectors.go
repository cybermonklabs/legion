package main

import (
	"fmt"
	"math"
)

var walBytesPerSecond = &integerRule{Min: 1, Max: math.MaxInt64, Expected: "a positive whole number of bytes, such as 2097152"}

var _ = declareSettingGroup(settingGroup{
	Order: 98,
	Settings: []setting{
		{Name: "DISPATCH_MEANING_FILL_DUTY", Default: "`0.25`", Required: "no",
			Description: "The share of its own time each of the meaning vector fill and the block text compaction pass spends in batches, from 0.001 to 1. After a batch, each sleeps at least the batch duration times (1/duty − 1). Read at boot."},
		{Name: "DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", Default: "`2097152` (2 MiB)", Required: "no",
			Integer:     walBytesPerSecond,
			Description: "The cluster write-ahead log rate each of the meaning vector fill and the block text compaction pass paces to, as a positive whole number of bytes per second. Other writers contribute, so a busier database slows each pass, but never the block text compaction pass below 5% of its own time. Read at boot."},
		{Name: "DISPATCH_MEANING_GRAPH_BUILD_MEMORY", Default: "`1GB`", Required: "no",
			Description: "The most `maintenance_work_mem` the meaning graph builds hold together, and so the most one build gets, written as PostgreSQL writes it: a whole number and `kB`, `MB`, `GB` or `TB`, each 1024 of the one below, at least `64MB`. Each graph build gets its graph's row count times 2,769 bytes (the issue, ask and message graphs) or 845 bytes (the document and comment graphs), times 1.25, at least 64 MB; builds run side by side, largest first, while their memory together stays within this. A graph that needs more builds last, alone, at this value, and outgrows into pgvector's slower build on disk, logged at WARN. Set it by the database's tier: the smaller of a quarter of its memory and 7/12 of its memory less `shared_buffers`. While `DISPATCH_MEANING_GRAPH_BUILD_WORKERS` is above 0, a value above 44 GiB refuses startup. Anything else refuses startup, naming the setting. Read at boot."},
		{Name: "DISPATCH_MEANING_GRAPH_BUILD_CPUS", Default: "`1`", Required: "no",
			Integer:     &integerRule{Min: 1, Max: math.MaxInt, Expected: "a whole number of at least 1"},
			Description: "The most CPUs the meaning graph builds use together, a whole number of at least 1 plus `DISPATCH_MEANING_GRAPH_BUILD_WORKERS`: each build counts one CPU and one for each worker until it only waits for older snapshots, and at most twice this many builds are in flight, and never more than the connections of the system pool less two. The system pool is `DISPATCH_POOL_SIZE_SHARED` less the six connections of the background index builds' pool and those of the request pool. Set it to an eighth of the database's vCPUs. Anything else refuses startup, naming the setting. Read at boot."},
		{Name: "DISPATCH_MEANING_GRAPH_BUILD_WORKERS", Default: "`0`", Required: "no",
			Integer:     &integerRule{Min: 0, Max: maxGraphBuildWorkers, Expected: fmt.Sprintf("a whole number from 0 to %d", maxGraphBuildWorkers)},
			Description: "Each meaning graph build's `max_parallel_maintenance_workers`, a whole number from 0 to 8 and below `DISPATCH_MEANING_GRAPH_BUILD_CPUS`. A value above 0 says the database's dynamic shared memory holds the whole memory budget at once (a parallel build asks for one segment of nearly its memory) and that `max_worker_processes` and `max_parallel_workers` have room for the builds' workers; with 0 each build is serial and asks for no segment. Anything else refuses startup, naming the setting. Read at boot."},
	},
})
