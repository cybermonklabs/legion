package main

var _ = declareSettingGroup(settingGroup{
	Order: 97,
	Settings: []setting{
		{Name: "DISPATCH_CREATE_TASK_PULL_REQUEST", Default: "`off`", Required: "no",
			Description: "Set to `on` to let Dispatch introduce `pull_request` into a plan that holds none. With `off` or unset, stored values remain readable and edits can keep them. In production, enable only after every daemon that reads plans from this Dispatch runs a release that reads the attribute. Restart Dispatch to apply the setting. Any other value refuses startup."},
	},
})
