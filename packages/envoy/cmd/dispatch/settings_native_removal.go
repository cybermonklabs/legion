package main

var _ = declareSettingGroup(settingGroup{
	Order: 97,
	Settings: []setting{
		{Name: "DISPATCH_NATIVE_REMOVAL_STEP", Required: "yes",
			Description: "The native follow-removal step's value for this stack, `on` or `off`, which `/healthz` reports as `native_removal.setting`. envoy-infra's `gcp:Dispatch` renders it from its `nativeRemovalStep` input in every mode that runs Dispatch. The server refuses to start while it is unset or holds any other value, naming the setting, and `config check` reports it the same way; every other command, `migrate` and `migrate wait` among them, takes any value or none."},
	},
})
