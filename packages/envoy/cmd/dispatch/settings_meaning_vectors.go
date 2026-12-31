package main

import "math"

var _ = declareSettingGroup(settingGroup{
	Order: 98,
	Settings: []setting{
		{Name: "DISPATCH_MEANING_FILL_DUTY", Default: "`0.25`", Required: "no",
			Description: "The share of its own time each of the meaning vector fill and the block text compaction pass spends in batches, from 0.001 to 1. After a batch, each sleeps at least the batch duration times (1/duty − 1). Read at boot."},
		{Name: "DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", Default: "`2097152` (2 MiB)", Required: "no",
			Integer:     &integerRule{Min: 1, Max: math.MaxInt64, Expected: "a positive whole number of bytes, such as 2097152"},
			Description: "The cluster write-ahead log rate each of the meaning vector fill and the block text compaction pass paces to, as a positive whole number of bytes per second. Other writers contribute, so a busier database slows each pass, but never the block text compaction pass below 5% of its own time. Read at boot."},
	},
})
