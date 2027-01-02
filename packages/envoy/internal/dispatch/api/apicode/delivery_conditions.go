package apicode

var (
	// ForwardMergeQueryInvalid is a forward read without a branch or two immutable commits.
	ForwardMergeQueryInvalid = Condition{"forward merge query invalid"}
)

var (
	// MergeBotDayInvalid is a merge-bot read's day that is no UTC date, YYYY-MM-DD: GET
	// /api/v2/merge-bot/groups and /shadow.
	MergeBotDayInvalid = Condition{"merge bot day invalid"}
	// MergeBotDayBeforeRetention is a groups or shadow report for a day wholly before the cutoff.
	MergeBotDayBeforeRetention = Condition{"merge bot day before retention"}
	// MergeBotStateBeforeRetention is a read of the merge bot state at a time before the group
	// history retention cutoff.
	MergeBotStateBeforeRetention = Condition{"merge bot state time before group history retention"}
	// MergeBotCommitInvalid is a target report query that does not name a full staging commit.
	MergeBotCommitInvalid = Condition{"merge bot commit invalid"}
)

var (
	// MergeBotUnconfigured is a request to a merge-bot read, GET /api/v2/merge-bot/groups or
	// /shadow, on a Dispatch that holds no merge bot records (api.Deps.MergeBot nil).
	MergeBotUnconfigured = Condition{"merge bot unconfigured"}
	// MergeBotRepositoryUnserved is a read of a repository outside this process's merge window, GET
	// /api/v2/merge-bot/shadow or /api/v2/merge-window/tail.
	MergeBotRepositoryUnserved = Condition{"merge bot repository unserved"}
)
