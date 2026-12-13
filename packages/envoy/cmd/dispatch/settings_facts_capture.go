package main

var _ = declareSettingGroup(settingGroup{
	Order: 93,
	Settings: []setting{
		{Name: "DISPATCH_FACTS_CALLER_CAPTURE", Default: "`off`", Required: "no",
			Description: "`on` records the Legion facts consumer's callers, approved ordered inputs and lifecycle on stderr for a temporary private production capture. Unset or `off` installs no capture tracer and keeps no capture state. Any other value refuses startup. Records contain private identifiers: retain them only in the deployment's private evidence store. Turn this setting off through the ordinary deployment before removing the observer or pinning a build that no longer reads it."},
	},
})
