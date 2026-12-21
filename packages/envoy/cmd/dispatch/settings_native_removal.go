package main

var _ = declareSettingGroup(settingGroup{
	Order: 97,
	Settings: []setting{
		{Name: "DISPATCH_NATIVE_REMOVAL_STEP", Required: "yes",
			Description: "The native follow-removal step's value for this stack, `on` or `off`, which `/healthz` reports as `native_removal.setting`. The server refuses to start while it is unset or holds any other value, naming the setting; the subcommands do not read it."},
	},
})
