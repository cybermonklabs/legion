package apicode

var (
	// ForwardMergeQueryInvalid is a forward read without a branch or two immutable commits.
	ForwardMergeQueryInvalid = Condition{"forward merge query invalid"}
)

var (
	// MergeBotDayInvalid is a merge-bot read's day that is no UTC date, YYYY-MM-DD: GET
	// /api/v2/merge-bot/groups and /shadow.
	MergeBotDayInvalid = Condition{"merge bot day invalid"}
)

var (
	// MergeBotUnconfigured is a request to a merge-bot read, GET /api/v2/merge-bot/groups or
	// /shadow, on a Dispatch that holds no merge bot records (api.Deps.MergeBot nil).
	MergeBotUnconfigured = Condition{"merge bot unconfigured"}
	// MergeBotRepositoryUnserved is a shadow read of a repository outside this process's merge window.
	MergeBotRepositoryUnserved = Condition{"merge bot repository unserved"}
)

var (
	// VerificationOff is a request to GET /api/v2/verification while DISPATCH_VERIFICATION is off.
	VerificationOff = Condition{"verification off"}
	// VerificationNumberInvalid is a verification read whose number is no positive whole number.
	VerificationNumberInvalid = Condition{"verification number invalid"}
	// VerificationPullRequestUnknown is a verification read with no revision of a pull request that
	// Dispatch holds no open or merged head of, or that no issue owns (verification_pr_issue).
	VerificationPullRequestUnknown = Condition{"verification pull request unknown"}
	// VerificationRevisionAndLive is a verification read that asks for a stored revision and for a
	// decision made for the read (live=true) together.
	VerificationRevisionAndLive = Condition{"verification revision and live"}
	// VerificationRevisionUnknown is a verification read whose revision names no stored decision of
	// the pull request.
	VerificationRevisionUnknown = Condition{"verification revision unknown"}
)
