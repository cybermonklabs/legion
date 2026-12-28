package main

var _ = declareSettingGroup(settingGroup{
	Order: 1240,
	Settings: []setting{
		{Name: "DISPATCH_TEST_DEFINE_BOUND", Default: "`2m30s`", Required: "no",
			Description: "Shortens the 150-second bound from starting a Define to finishing it, including any recovered attempt; a positive Go duration of at most `2m30s`. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
