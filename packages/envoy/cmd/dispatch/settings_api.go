package main

var _ = declareSettingGroup(settingGroup{
	Order: 126,
	Settings: []setting{
		{Name: "DISPATCH_TEST_DEFINE_BOUND", Default: "`2m30s`", Required: "no",
			Description: "How long a test process lets one Define run before it ends the Define and the statement its database holds, in place of the 150 seconds a deployment allows; a positive Go duration of at most `2m30s`. Set only with `DISPATCH_TEST_HOOKS=1`. The browser harness sets `10s` where its server calls the stand-in model; `packages/dispatch/e2e/run-server.sh` sets it and says why."},
	},
})
