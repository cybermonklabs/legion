package store

var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion          = savedStartPullVersion
	CoreAgentWaitVersion           = coreAgentWaitVersion
	StartFreshVersion              = startFreshVersion
	EndedUnmergedVersion           = endedUnmergedVersion
	VerifyingOverVersion           = verifyingOverVersion
	CarriedTaskAttestationsVersion = carriedTaskAttestationsVersion
)

const PullRequestDraftVersion = 20261212225005

const AttestationBlockIdentityVersion = 20261222161400

const DismissedReviewsVersion = 20261222161500

const IssueStoppedByVersion = 20261225183748
