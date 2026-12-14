package main

var _ = declareSettingGroup(settingGroup{
	Order: 92,
	Settings: []setting{
		{Name: "DISPATCH_ISSUE_CREATE_SCOPE", Default: "`off`", Required: "no",
			Description: "Set to `on` to refuse issue creation, with `403 ISSUE_CREATE_SCOPE_REQUIRED`, to a credential without `issue-create`, and to one whose creation grant is bound to a project other than the issue's. Both issue APIs and external imports use this refusal before writing anything. Every other access, P0 and parent rule still applies. Unset or `off` preserves existing create behavior; any other value refuses startup. Leave it off until scope clients, controller grants, shared instructions and canonical child-view selection are deployed."},
	},
})
