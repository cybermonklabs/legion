package main

var _ = declareSettingGroup(settingGroup{
	Order: 83,
	Settings: []setting{
		{Name: "DISPATCH_CANCEL_APP_CLIENT_ID", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Description: "Client ID of the merge-group cancel's own GitHub App, a second App apart from the `DISPATCH_APP_*` one, which names it in the JWT its private key signs. Only the merge-group cancel calls GitHub as this App, each time with a token of one repository: Actions read and Contents read to read, Actions write alone to force-cancel. Set with some and not all of the three `DISPATCH_CANCEL_APP_*` settings, it refuses startup naming those left unset."},
		{Name: "DISPATCH_CANCEL_APP_ID", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Description: "The cancel App's numeric ID, a positive decimal number: the GitHub rate limits every process shares hold that App's own calls under `app:<ID>`, apart from the `DISPATCH_APP_*` App's. Any other value refuses startup."},
		{Name: "DISPATCH_CANCEL_APP_PEM_B64", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Description: "The cancel App's private key, as a PEM or the base64 of a PEM, read as `DISPATCH_APP_PEM_B64` is: a key that does not parse refuses startup, naming the variable and never the key. With `DISPATCH_DEV_SIGNIN=1` it must be a throwaway, and `DISPATCH_GITHUB_API_BASE` must name a loopback host."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 133,
	Settings: []setting{
		{Name: "DISPATCH_TEST_RECONCILE_AT_START", Required: "no",
			Description: "Set to `1` so a test process runs the delivery reconcile's first pass as it starts, rather than at a random moment within its first 5 minutes, for an end-to-end test that must see a pass inside its window. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 137,
	Settings: []setting{
		{Name: "DISPATCH_TEST_MERGE_BOT_FAST", Required: "no",
			Description: "Set to `1` so a test process's merge bot ticks every second, claims its staging step every 2 seconds, cancels a staging whose run has not started after 10 seconds and binds a CI send's run after 2 seconds, in place of a deployment's minute, 2 minutes, 10 minutes and 2 minutes, for an end-to-end test whose holds, verdicts, tree checks and recoveries need repeated polls. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 140,
	Settings: []setting{
		{Name: "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
			Description: "How often a test process's delivery reconcile pass runs, in place of the five minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
