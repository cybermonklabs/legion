package main

var _ = declareSettingGroup(settingGroup{
	Order: 94,
	Settings: []setting{
		{Name: "DISPATCH_MEANING_FILL_DUTY", Default: "`0.25`", Required: "no",
			Description: "The share of its own time the meaning vector fill spends in batches, from 0.001 to 1. After a batch, it sleeps at least the batch duration times (1/duty − 1). Read at boot."},
		{Name: "DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", Default: "`2097152` (2 MiB)", Required: "no",
			Description: "The cluster write-ahead log rate the meaning vector fill paces to, as a positive whole number of bytes per second. Other writers contribute, so a busier database slows the fill. Read at boot."},
		{Name: "DISPATCH_MEANING_FILL_BATCH", Default: "`200`", Required: "no",
			Description: "How many sources the meaning vector fill's first batch reads, a positive whole number. A batch that passes its 3.5-second statement bound rolls back and the next one reads half as many. The fill logs the size it begins with. Read at boot."},
		{Name: "DISPATCH_MEANING_REPAIR_BATCH", Default: "`1`", Required: "no",
			Description: "How many copies each batch of a meaning vector owner repair walks: 1, the only value it takes, since each copy a batch writes is a graph insert of up to 1.9 seconds cold and a batch is one transaction, which must end within 5 seconds. Each batch ends at 4.5 seconds, and logs `dispatch: meaning vector owner repair batch committed` with its size. Read at boot."},
	},
})
