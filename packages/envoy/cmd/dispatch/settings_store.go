package main

var _ = declareSettingGroup(settingGroup{
	Order: 1280,
	Settings: []setting{
		{Name: migrateTestRetryBudgetSetting, Required: "no",
			Description: "Set the retry budget for a test of `envoy-dispatch migrate` giving up on a held lock. The production lock timeout is unchanged. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
