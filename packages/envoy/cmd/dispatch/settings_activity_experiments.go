package main

var _ = declareSettingGroup(settingGroup{
	Order: 117,
	Settings: []setting{
		{Name: "DISPATCH_ACTIVITY_EXPERIMENTS", Default: "`off`", Required: "no",
			Description: "`on` serves `GET /api/v2/activity` with `by=experiment`: the experiments of a project, each marked on its issues by the label `experiment:<id>`, and with `include=numbers` what each delivered, what it cost and how its agent time splits. Unset, empty or `off` leaves that reader out, and the route answers 404 for `by=experiment` with nothing read. Any other value refuses startup."},
	},
})
