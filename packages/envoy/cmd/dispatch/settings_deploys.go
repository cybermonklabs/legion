package main

var _ = declareSettingGroup(settingGroup{
	Order: 880,
	Settings: []setting{
		{Name: "DISPATCH_DEPLOY_RECORDER_ROWS", Default: "no deploy recorder grants", Required: "no",
			Description: "Whitespace-separated `SERVICE=SESSION=REPO=PROGRAM` entries naming the verified workflow service and session allowed to write each repository and program with a deploy-only token. A malformed entry or a repeated repository and program refuses startup. Unset, deploy-only tokens can read their own identity but cannot record a deploy."},
	},
})
