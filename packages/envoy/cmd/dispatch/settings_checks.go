package main

var _ = declareSettingGroup(settingGroup{
	Order: 81,
	Settings: []setting{
		{Name: "DISPATCH_VERDICT_APP_ID", Required: "no",
			Description: "The verdict App's numeric ID, the App that writes the `legion-verdict` check run: the CI reconcile pass records a `tester` or `architect` check run only from that App and no `legion-verdict` run from any App, and leaves that App's check suites out of the record, as the listener does under `ENVOY_VERDICT_APP_ID`. Give it the listener's value so both programs accept `tester` and `architect` check runs from the same App. A value that is not a positive decimal number refuses startup. Unset or blank, the pass reads `DISPATCH_REVIEWER_APP_ID` in its place; with neither set, it records no verdict check run and leaves out no App's suites by this setting. Set or unset, the pass records only the check suites whose App can hold a head, GitHub Actions' or one naming no App."},
		{Name: "DISPATCH_REVIEWER_APP_ID", Required: "no",
			Description: "The verdict App's numeric ID under its former name, read only while `DISPATCH_VERDICT_APP_ID` is unset or blank. A value that is not a positive decimal number is logged at WARN and kept as it was set, which matches no App."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 136,
	Settings: []setting{
		{Name: "DISPATCH_TEST_CI_RECONCILE_AT_START", Required: "no",
			Description: "Set to `1` so a test process makes its first CI reconcile tick at startup rather than waiting the five minutes a deployment waits. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 138,
	Settings: []setting{
		{Name: "DISPATCH_TEST_CI_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
			Description: "How often a test process's CI reconcile pass runs, in place of the five minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", Default: "the CI reconcile's interval after each pass's start: `5m`, or `DISPATCH_TEST_CI_RECONCILE_INTERVAL`", Required: "no",
			Description: "When each CI reconcile pass of a test process ends, instead of the interval after its start. Accepts an RFC 3339 moment or `none` for no end. A test that waits for a complete pass sets its own give-up moment, so a short interval does not interrupt the pass. The interval stays the loop's period. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
	},
})
