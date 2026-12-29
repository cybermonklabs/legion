package main

var _ = declareSettingGroup(settingGroup{
	Order: 1280,
	Settings: []setting{
		{Name: migrateTestRetryBudgetSetting, Required: "no",
			Description: "Set the retry budget for a test of `envoy-dispatch migrate` giving up on a held lock. The production lock timeout is unchanged. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1375,
	Settings: []setting{
		{Name: "DISPATCH_TEST_DB_SAMPLE_INTERVAL", Default: "`1m`", Required: "no",
			Description: "How often a test process's database sampler reads the transaction ids, the WAL position and the CI reconcile's oldest owed head that `/metrics` serves, in place of the minute a deployment reads them at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DB_SIZE_INTERVAL", Default: "`24h`", Required: "no",
			Description: "How often a test process reads the size of each table and index of its schema that `/metrics` serves, in place of the day a deployment reads them at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DB_SIZE_RETRY", Default: "`1m`", Required: "no",
			Description: "How long a test process waits after a failed or incomplete table/index size read. A positive Go duration of at most `1m`, capped at the normal read interval. It shortens a lock-recovery test without changing the daily interval after a complete read. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
	},
})
