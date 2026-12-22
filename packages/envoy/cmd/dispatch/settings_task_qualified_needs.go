package main

const createTaskQualifiedNeedsSetting = "DISPATCH_CREATE_TASK_QUALIFIED_NEEDS"

var _ = declareSettingGroup(settingGroup{
	Order: 98,
	Settings: []setting{
		{Name: createTaskQualifiedNeedsSetting, Default: "`off`", Required: "no",
			Description: "Set to `on` to let a plan task introduce a `needs` reference to a task on another issue in the same issue tree. With `off` or unset, stored needs remain readable and edits can keep them. In production, enable only after every daemon that reads plans from this Dispatch runs a release that supports qualified needs. Restart Dispatch to apply the setting. Any other value refuses startup."},
	},
})
