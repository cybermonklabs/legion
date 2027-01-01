package main

import "math"

var _ = declareSettingGroup(settingGroup{
	Order: 83,
	Settings: []setting{
		{Name: "DISPATCH_CANCEL_APP_CLIENT_ID", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Description: "Client ID of the merge-group cancel's own GitHub App, a second App apart from the `DISPATCH_APP_*` one, which names it in the JWT its private key signs. Only the merge-group cancel calls GitHub as this App, each time with a token of one repository: Actions read and Contents read to read, Actions write alone to force-cancel. Set with some and not all of the three `DISPATCH_CANCEL_APP_*` settings, it refuses startup naming those left unset."},
		{Name: "DISPATCH_CANCEL_APP_ID", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Integer:     &integerRule{Min: 1, Max: math.MaxInt64, Expected: "the cancel App's numeric ID, a positive decimal number"},
			Description: "The cancel App's numeric ID, a positive decimal number: the GitHub rate limits every process shares hold that App's own calls under `app:<ID>`, apart from the `DISPATCH_APP_*` App's. Any other value refuses startup."},
		{Name: "DISPATCH_CANCEL_APP_PEM_B64", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Description: "The cancel App's private key, as a PEM or the base64 of a PEM, read as `DISPATCH_APP_PEM_B64` is: a key that does not parse refuses startup, naming the variable and never the key. With `DISPATCH_DEV_SIGNIN=1` it must be a throwaway, and `DISPATCH_GITHUB_API_BASE` must name a loopback host."},
	},
})
