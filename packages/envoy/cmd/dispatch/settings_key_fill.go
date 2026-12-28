package main

var _ = declareSettingGroup(settingGroup{
	Order: 101,
	Settings: []setting{
		{Name: "DISPATCH_KEY_FILL_DUTY", Default: "`0.25`", Required: "no",
			Description: "The share of its own time the key fill spends in batches, from 0.001 to 1. After a batch, it sleeps at least the batch duration times (1/duty − 1). The meaning vector fill has a share of its own, so the two shares add up while both run. Read at boot."},
		{Name: "DISPATCH_KEY_FILL_WAL_BYTES_PER_SECOND", Default: "`2097152` (2 MiB)", Required: "no",
			Description: "The cluster write-ahead log rate the key fill paces to, as a positive whole number of bytes per second. Other writers contribute, so a busier database slows the fill. The meaning vector fill has a rate of its own. Read at boot."},
	},
})
