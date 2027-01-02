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
	// MergeBotReadinessQueryInvalid is a first-readiness read, GET /api/internal/merge-bot/first-readiness,
	// whose numbers do not give 1 to 100 positive pull request numbers.
	MergeBotReadinessQueryInvalid = Condition{"merge bot readiness query invalid"}
	// MergeBotStateQueryInvalid is a read of the merge bot state, GET /api/internal/merge-bot/state,
	// whose at gives no RFC 3339 time.
	MergeBotStateQueryInvalid = Condition{"merge bot state query invalid"}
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

var (
	// VerificationOff is a request to GET /api/v2/verification while DISPATCH_VERIFICATION is off.
	VerificationOff = Condition{"verification off"}
	// VerificationNumberInvalid is a verification read whose number is no positive whole number.
	VerificationNumberInvalid = Condition{"verification number invalid"}
	// VerificationPullRequestUnknown is a verification read of a pull request that Dispatch holds no
	// head of, or that no issue owns (verification_pr_issue).
	VerificationPullRequestUnknown = Condition{"verification pull request unknown"}
)
