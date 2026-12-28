package main

var _ = declareSettingGroup(settingGroup{
	Order: 1350,
	Settings: []setting{
		{Name: "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START", Required: "no",
			Description: "Set to `1` so a test process runs the architecture import's first pass as it starts, rather than at a random moment within its first 5 minutes, for an end-to-end test that must see a pass inside its window. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
