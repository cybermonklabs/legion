package main

var _ = declareSettingGroup(settingGroup{
	Order: 850,
	Settings: []setting{
		{Name: "DISPATCH_REDELIVERY_HOOK", Required: "no",
			Description: "The hook the webhook redelivery sweep keeps its state under in the redelivery bucket, under keys that start with it and a dot: its cursor, its listing's progress, its back-fill marker, and the records and index entries of its deliveries, which it alone reads, decides and asks GitHub for. GitHub gives an event one GUID on every webhook it reaches, so two Apps' sweeps over one bucket need a hook each but one, or each would decide the other's delivery of an event both received and ask its own App for it, which GitHub answers 404. Unset or blank keeps the bucket's unprefixed keys, which hold the state of whichever App's sweep ran unset before, not of whatever App `DISPATCH_APP_*` names now. So a deployment that changes `DISPATCH_APP_*` to another App leaves the sweep of the App those keys belong to unset, which keeps their history, and gives the new App's sweep a hook of its own. One to 64 letters, digits, `-` and `_`, and none of `guid`, `pending`, `cursor`, `index`, `listing` and `since`; any other value refuses startup. `redeliver-webhooks` reads it too, and refuses such a value before it connects to anything."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1400,
	Settings: []setting{
		{Name: "DISPATCH_TEST_REDELIVERY_INTERVAL", Default: "`2m`", Required: "no",
			Description: "How often a test process's webhook redelivery sweep runs, in place of the two minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
