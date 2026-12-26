package main

const backfillSpacingSetting = "DISPATCH_TEST_CI_BACKFILL_SPACING"

var _ = declareSettingGroup(settingGroup{
	Order: 121,
	Settings: []setting{
		{Name: backfillSpacingSetting, Default: "`1s`", Required: "no",
			Description: "How far apart `envoy-dispatch ci-backfill` sends the calls of each installation, in place of the one second a deployment's run keeps; a positive Go duration, for a load test whose GitHub fake answers a larger rate limit while the backfill runs, and never a real deployment. The run's other bounds stay: each installation's calls in any 60 minutes stay within 40 % of the limit GitHub answers less its `--steady-hour` reading, and a call waits for the reset while the remaining count is at or under 60 % of the limit. A value other than `1s` is said in the line `ci-backfill: DISPATCH_TEST_CI_BACKFILL_SPACING: each installation's calls go at least <spacing> apart, in place of 1s` before the run reads anything. Set only with `DISPATCH_TEST_HOOKS=1`: without it, or with a value that is no positive Go duration, the command exits 2 before it connects to anything."},
	},
})
