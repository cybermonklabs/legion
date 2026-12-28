package main

var _ = declareSettingGroup(settingGroup{
	Order: 990,
	Settings: []setting{
		{Name: "DISPATCH_ISSUE_STREAM_BOUND", Default: "`130s`", Required: "no",
			Description: "Wall-clock bound on one streamed unpaged `GET /api/v1/issues` listing, a positive Go duration such as `130s`: the stream's context deadline, its connection write deadline, and its transaction's `idle_in_transaction_session_timeout`. net/http cancels the request when a write fails at that deadline as it does when the client closes, so a cancel at or after the deadline is the server's timeout and never the client's close: a stream it ends after its first write is logged with `aborted=true` and `stream_end=timeout`, never as `499`. Read once at boot; a value that is not a positive Go duration refuses startup."},
	},
})
