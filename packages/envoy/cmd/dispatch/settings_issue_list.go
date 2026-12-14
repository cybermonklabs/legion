package main

var _ = declareSettingGroup(settingGroup{
	Order: 93,
	Settings: []setting{
		{Name: "DISPATCH_ISSUE_STREAM_BOUND", Default: "`130s`", Required: "no",
			Description: "Wall-clock bound on one streamed unpaged `GET /api/v1/issues` listing, a positive Go duration such as `130s`: the stream's context deadline, its connection write deadline, and its transaction's `idle_in_transaction_session_timeout`. Read once at boot; a value that is not a positive Go duration refuses startup."},
	},
})
