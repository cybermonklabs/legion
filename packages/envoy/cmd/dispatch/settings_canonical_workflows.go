package main

var _ = declareSettingGroup(settingGroup{
	Order: 93,
	Settings: []setting{
		{Name: "DISPATCH_CANONICAL_WORKFLOWS_ENABLED", Default: "`false`", Required: "no",
			Description: "Set to `true` to permit new canonical work bindings, selections, reservations and management transitions. Unset or `false`, these operations are refused without changing canonical work. Legacy plans keep their existing behavior. Disabling this setting does not remove an existing binding or return bound work to independent execution. Any value other than `true`, `false` or unset refuses startup."},
	},
})
