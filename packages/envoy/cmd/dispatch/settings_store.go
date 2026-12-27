package main

var _ = declareSettingGroup(settingGroup{
	Order: 128,
	Settings: []setting{
		{Name: migrateTestRetryBudgetSetting, Required: "no",
			Description: "Set the retry budget for a test of `envoy-dispatch migrate` giving up on a held lock. The production lock timeout is unchanged. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: cursorFillBatchSetting, Required: "no",
			Description: "Set the cursor-fill batch size for a fixture that must span several batches. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
