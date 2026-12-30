package main

var _ = declareSettingGroup(settingGroup{
	Order: 103,
	Settings: []setting{
		{Name: "DISPATCH_ISSUE_STREAM_BOUND", Default: "`130s`", Required: "no",
			Description: "Wall-clock bound for streamed v1 issue and project artifact lists. Set a positive Go duration such as `130s`. The stream uses one deadline for its context, connection reads and writes, and timeout logging. Its database transaction uses the same duration as its idle timeout. If the deadline ends a stream after writing starts, the access log records `aborted=true` and `stream_end=timeout`. The server reads this setting at startup."},
	},
})
