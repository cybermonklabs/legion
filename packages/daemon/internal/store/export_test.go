package store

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

const DismissedReviewsVersion = 20261222161500

// PullRequestSentReadVersionForRecord is pullRequestSentReadVersion, the version of
// 20261223191225_pull_request_sent_read, which adds pull_requests.sent_read: record's reads and
// writes of a pull request name it, so a fixture below it that reads or writes a pull request
// through record applies it first (applyVersion).
const PullRequestSentReadVersionForRecord = pullRequestSentReadVersion
