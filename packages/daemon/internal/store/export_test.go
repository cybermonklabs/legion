package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion) and the versions of the migrations that add the saved-start pull-request columns
// (savedStartPullVersion), the draft columns (PullRequestDraftVersion),
// plan_tasks.agent_wait_effect (coreAgentWaitVersion), the task block identities
// (AttestationBlockIdentityVersion: plan_tasks.block_id and step_starts.block_id),
// plan_tasks.start_fresh (startFreshVersion) and the dismissed reviews' pull-request columns
// (DismissedReviewsVersion), which this release's run, plan and pull-request readers name. A
// test that reads the daemon's state through internal/projection cannot be part of this package,
// since projection imports internal/api, which imports this package, so such a test is
// store_test's, and it runs under this package's TestMain.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion = savedStartPullVersion
	CoreAgentWaitVersion  = coreAgentWaitVersion
	StartFreshVersion     = startFreshVersion
)

const PullRequestDraftVersion = 20261212225005

const AttestationBlockIdentityVersion = 20261222161400

// DismissedReviewsVersion is the version of 20261222161500_dismissed_reviews, which adds
// pull_requests.dismissed_review_ids and the review-order columns with defaults: record's reads
// and writes of a pull request name them, so a fixture below it that reads or writes a pull
// request through record applies it first (applyVersion).
const DismissedReviewsVersion = 20261222161500

// PullRequestSentReadVersionForRecord is pullRequestSentReadVersion, the version of
// 20261223191225_pull_request_sent_read, which adds pull_requests.sent_read: record's reads and
// writes of a pull request name it, so a fixture below it that reads or writes a pull request
// through record applies it first (applyVersion).
const PullRequestSentReadVersionForRecord = pullRequestSentReadVersion
