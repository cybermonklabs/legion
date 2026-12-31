package main

var _ = declareSettingGroup(settingGroup{
	Order: 85,
	Settings: []setting{
		{Name: "DISPATCH_REDELIVERY_HOOK", Required: "no",
			Description: "The hook whose webhook redelivery rate-limit hold Dispatch carries between the GitHub rate limits in its database and the redelivery bucket of the Envoy listener's sweep: the hook a build of Dispatch that ran the sweep itself kept its state under, which is the listener's `ENVOY_WEBHOOK_REDELIVERY_HOOK` where the listener sweeps Dispatch's own App. Every 30 seconds, and at start, Dispatch carries a limit still in force of that build's backoff (scope `redelivery`, or `redelivery.<hook>`) or of the App (scope `app`) into the hook's `hold` in the bucket, and the bucket's hold into the backoff's scope alone, so neither sweep asks GitHub inside a limit the other met, and a Dispatch rolled back to such a build waits out the listener's hold. The hook's `gate` in the same bucket, which the listener's sweep waits for, is the one a Dispatch of this release opens while it holds that build's sweep's lease (`webhook-redelivery`); `envoy-dispatch redelivery-handoff` reads the setting too. Unset or blank is the App hook, the bucket's unprefixed keys. A value that is not 1 to 64 letters, digits, `-` and `_`, or that is a first token of the App hook's own keys, refuses startup naming the setting."},
	},
})
