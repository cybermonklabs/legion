package apicode

var (
	// ForwardMergeQueryInvalid is a forward read without a branch or two immutable commits.
	ForwardMergeQueryInvalid = Condition{"forward merge query invalid"}
)

var (
	// MergeBotDayInvalid is a merge-bot read's day that is no UTC date, YYYY-MM-DD: GET
	// /api/v2/merge-bot/groups and /shadow.
	MergeBotDayInvalid = Condition{"merge bot day invalid"}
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
	// MergeBotStopWaitEnded is a change of PATCH /api/v2/settings that committed and left an
	// operator's stop standing, whose request ended while it waited out the sends that the merge bot
	// began before it.
	MergeBotStopWaitEnded = Condition{"merge bot stop wait ended"}
)
