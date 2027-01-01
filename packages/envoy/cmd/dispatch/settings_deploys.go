package main

import "math"

var _ = declareSettingGroup(settingGroup{
	Order: 92,
	Settings: []setting{
		{Name: "DISPATCH_DEPLOY_RECORDER_ROWS", Default: "no deploy recorder grants", Required: "no",
			Description: "Whitespace-separated `SERVICE=SESSION=REPO=PROGRAM` entries naming the verified workflow service and session allowed to write each repository and program with a deploy-only token. A malformed entry, a repeated repository and program, or the program `delivery`, which the delivery timeline writes itself, refuses startup. Unset, deploy-only tokens can read their own identity but cannot record a deploy."},
		{Name: "DISPATCH_DEPLOY_RECORDER_ORIGIN", Default: "no Apply receipts", Required: "no",
			Integer:     &integerRule{Min: 1, Max: math.MaxInt64, Expected: "a GitHub repository id, a positive decimal number"},
			Description: "The GitHub repository id, a positive decimal number, whose workflow runs produce the Apply receipts this deployment takes: `apply_receipt.origin_repository_id` must equal it, so a receipt of a run in any other repository is refused `400 DEPLOY_RECEIPT_INVALID`. Any other value refuses startup. Unset, every post carrying `apply_receipt` is refused."},
	},
})
