package main

import (
	"math"
)

var _ = declareSettingGroup(settingGroup{
	Order: 830,
	Settings: []setting{
		{Name: "DISPATCH_CANCEL_APP_CLIENT_ID", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Description: "Client ID of the merge-group cancel's own GitHub App, a second App apart from the `DISPATCH_APP_*` one, which names it in the JWT its private key signs. Only the merge-group cancel calls GitHub as this App, each time with a token of one repository: Actions read and Contents read to read, Actions write alone to force-cancel. Set with some and not all of the three `DISPATCH_CANCEL_APP_*` settings, it refuses startup naming those left unset."},
		{Name: "DISPATCH_CANCEL_APP_ID", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Integer:     &integerRule{Min: 1, Max: math.MaxInt64, Expected: "the cancel App's numeric ID, a positive decimal number"},
			Description: "The cancel App's numeric ID, a positive decimal number: the GitHub rate limits every process shares hold that App's own calls under `app:<ID>`, apart from the `DISPATCH_APP_*` App's. Any other value refuses startup."},
		{Name: "DISPATCH_CANCEL_APP_PEM_B64", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Description: "The cancel App's private key, as a PEM or the base64 of a PEM, read as `DISPATCH_APP_PEM_B64` is: a key that does not parse refuses startup, naming the variable and never the key. With `DISPATCH_DEV_SIGNIN=1` it must be a throwaway, and `DISPATCH_GITHUB_API_BASE` must name a loopback host."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1320,
	Settings: []setting{
		{Name: "DISPATCH_TEST_RECONCILE_AT_START", Required: "no",
			Description: "Set to `1` so a test process runs the delivery reconcile's first pass as it starts, rather than at a random moment within its first 5 minutes, for an end-to-end test that must see a pass inside its window. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1360,
	Settings: []setting{
		{Name: "DISPATCH_TEST_MERGE_BOT_FAST", Required: "no",
			Description: "Set to `1` so a test process's merge bot ticks every second, claims its staging step every 2 seconds and cancels a staging whose run has not started after 10 seconds, in place of a deployment's minute, 2 minutes and 10 minutes, for an end-to-end test whose holds, verdicts and recoveries need repeated polls. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1380,
	Settings: []setting{
		{Name: "DISPATCH_TEST_DELIVERY_SHORT_HOLDS", Required: "no",
			Description: "Set to `1` to halve the lease expiry, renewal and standby poll intervals of the two delivery intakes in a test process, and to deliver an event whose write was not stored again after 1 second instead of 10. The loss margin does not change. Requires `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DELIVERY_STANDBY_REPORTS", Required: "no",
			Description: "Set to `1` to report each standby decision of a test process's delivery intake without changing its lease or timers. Requires `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1410,
	Settings: []setting{
		{Name: "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
			Description: "How often a test process's delivery reconcile pass runs, in place of the five minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1430,
	Settings: []setting{
		{Name: "DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY", Default: "`1h`", Required: "no",
			Description: "How long a test process's delivery reconcile leaves an open pull request of a fork's parent, which Dispatch learned from the fork's commit and no event reaches, after its last read before it reads it again, in place of the hour a deployment leaves it; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE", Default: "the delivery reconcile's interval after each pass's start: `5m`, or `DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL`", Required: "no",
			Description: "When each delivery reconcile pass of a test process ends, instead of the interval after its start; the CI-results repair keeps a fifth of the interval measured from the pass's start. Accepts an RFC 3339 moment or `none` for no end. A test that waits for a complete pass sets its own give-up moment, so a short interval does not interrupt the pass. The interval stays the loop's period. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
	},
})
