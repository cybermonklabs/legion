package store

// The external test package (store_test) shares these fixtures: an empty database of its own,
// its embedded migrations applied through a version, and one embedded migration applied out of
// stamp order. The versions below let a fixture stage the schema the current run and plan readers
// need without applying the migration under test. Tests that read through projection run in
// store_test under this package's TestMain because projection imports api, which imports store.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion  = savedStartPullVersion
	CoreAgentWaitVersion   = coreAgentWaitVersion
	VerifyingWaitVersion   = verifyingWaitVersion
	PlanTaskAttestsVersion = planTaskAttestsVersion
	StartFreshVersion      = startFreshVersion
	CIFixesVersion         = ciFixesVersion
)

const PullRequestDraftVersion = 20261212225005
