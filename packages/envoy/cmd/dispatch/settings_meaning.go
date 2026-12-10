package main

var _ = declareSettingGroup(settingGroup{
	Order: 93,
	Settings: []setting{
		{Name: "DISPATCH_MEANING_FILL_DUTY", Default: "`0.25`", Required: "no",
			Description: "The share of its own time the meaning codes fill spends in batches, a number above 0 and at most 1: after a batch that took t, the fill sleeps at least t × (1/duty − 1). Read once at boot; any other value refuses startup, naming the variable."},
		{Name: "DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", Default: "`2097152` (2 MiB)", Required: "no",
			Description: "The write-ahead log a second the meaning codes fill paces to, a positive whole number of bytes: after a batch that took t while the cluster wrote w bytes of log, the fill sleeps at least w / rate − t. The log is the whole cluster's, other writers included, so a busier database slows the fill. Read once at boot; any other value refuses startup, naming the variable."},
	},
})
