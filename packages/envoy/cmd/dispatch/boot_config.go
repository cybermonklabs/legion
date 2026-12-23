//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
package main

import (
	"log/slog"
	"net/netip"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenfd"
)

type bootConfig struct {
	DatabaseURL string
	// MigrateStep makes the server wait for release work instead of running it at boot.
	MigrateStep bool
	// AgentTokens is DISPATCH_AGENT_TOKEN parsed: every value the API accepts as the shared agent
	// token, the first the current one. Nil when the setting is unset or empty: the API then
	// accepts no shared agent token.
	AgentTokens *auth.SharedAgentTokens
	// ProjectOwnerFallback is DISPATCH_PROJECT_OWNER_FALLBACK, a lowercase email: the full member
	// the boot makes the owner of every project with no owner (projectowners.EnsureProjectOwners); empty
	// gives none, and the boot then refuses to serve while a project has no owner.
	ProjectOwnerFallback string
	// Admins is DISPATCH_ADMINS: the lowercase emails of the people who list the deployment's
	// members and set a member's kind (api.Deps.Admins), and who read and change every project's
	// access record, though not its content. Empty names nobody, and the member routes then admit
	// no caller.
	Admins []string
	// AccessAccounts is DISPATCH_ACCESS_ACCOUNTS, its comma-separated entries, each a subject bound
	// to one of OIDCIssuers (serviceSubjects): the verified service-account tokens that read the
	// project and person access answers (api.Deps.AccessAccounts). Empty names none, and those
	// routes then admit no caller.
	AccessAccounts []api.ServiceSubject
	// ParentStatusRuleProjects is DISPATCH_PARENT_STATUS_RULE_PROJECTS: the keys of the projects
	// the parent-status rule holds in (parentStatusRuleProjects). main makes the rule from them
	// (api.NewParentStatusRule), which refuses a key that no project has, and builds the server with
	// it; its repair (api.RunParentStatusRepairAtBoot) runs before a release serves and once a
	// step-on process is ready. Empty is the rule off.
	ParentStatusRuleProjects []string
	// NewIssueLabel and NewIssueSession are DISPATCH_NEW_ISSUE_LABEL and
	// DISPATCH_NEW_ISSUE_SESSION: the label an issue the search bar files from a person's typed
	// words carries, and the session that issue is routed to and its first message is sent to.
	// Empty is a deployment that configured neither: the issue carries no label, and no
	// conversation is started on it.
	NewIssueLabel   string
	NewIssueSession string
	// SpecRoots is DISPATCH_SPEC_ROOTS: the issue keys of the roots of The Spec, separated by
	// commas (specRootsSetting), which main builds the form of The Spec from (api.NewSpecForm).
	// Empty names no root.
	SpecRoots                string
	EnvoyURL                 string
	GitHubAPIBase            string
	ResultsGitHubTokenSource githubapp.RepositoryTokenSource
	// GitHubLink is the GitHub account link's settings (readGitHubLink): the App's client id
	// (DISPATCH_APP_CLIENT_ID), its OAuth client secret (DISPATCH_GITHUB_LINK_CLIENT_SECRET),
	// the GitHub web origin (DISPATCH_GITHUB_WEB_ORIGIN) and the one callback the App registers
	// (DISPATCH_GITHUB_LINK_CALLBACK_URL), passed to the router (routes.AppContextOptions.GitHubLink).
	GitHubLink routes.GitHubLink
	// VerdictAppID is DISPATCH_VERDICT_APP_ID or, when it is blank, DISPATCH_REVIEWER_APP_ID.
	// Configure the same App as the listener's ENVOY_VERDICT_APP_ID to keep its suites out of CI.
	// Set or empty, the CI reconcile pass records only the suites whose App can hold a head
	// (contracts.GithubSuiteCanHold).
	VerdictAppID string
	// RedeliveryHook is DISPATCH_REDELIVERY_HOOK, the hook whose state the webhook redelivery
	// sweep keeps (redeliver.Sweeper.Hook, redeliveryHook); empty keeps the bucket's unprefixed
	// keys, the state of whichever App's sweep ran with no hook before.
	RedeliveryHook string
	// ClosePullRequests is true only when DISPATCH_CLOSE_PULL_REQUESTS is set to on.
	ClosePullRequests bool
	// MergeWindowRepos is DISPATCH_MERGE_WINDOW_REPOS, the repositories whose merge window facts
	// the intake records, the merge window reconcile reads and the window's evaluator judges
	// (mergeWindowRepos); empty turns the window off.
	MergeWindowRepos []string
	// MergeWindowWorkerURL is DISPATCH_MERGE_WINDOW_WORKER_URL, the conflict worker shared by the
	// merge window's evaluator and the forward-merge API read (mergeWindowWorkerURL); set whenever
	// MergeWindowRepos names a repository.
	MergeWindowWorkerURL string
	// MergeWindowQueueCaps is DISPATCH_MERGE_WINDOW_QUEUE_CAPS, each repository's configured queue
	// cap: the most entries its merge queue holds before the window's evaluator frees no more pull
	// requests (mergeWindowQueueCaps). A cap applies only while the recorded base-branch required
	// checks include the exact name merge-window; otherwise the effective cap is 0.
	// A repository it does not name has no cap.
	MergeWindowQueueCaps mergewindow.QueueCaps
	// MergeBotModes is DISPATCH_MERGE_BOT_MODES, each repository's merge bot mode (mergeBotModes);
	// a repository it does not name is off.
	MergeBotModes mergebot.Modes
	// MergeBotGroupSizes is the configured maximum N for each enabled repository.
	MergeBotGroupSizes mergebot.GroupSizes
	// MergeBotStacks is DISPATCH_MERGE_BOT_STACKS, the repositories whose stack route is proven
	// (mergeBotStacks); land mode leaves every layer of a GitHub stack out elsewhere.
	MergeBotStacks mergebot.Stacks
	// MergeBotBroker is DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE
	// (mergeBotBroker): the broker the merge bot's GitHub writes take their profiles from, zero for
	// none.
	MergeBotBroker brokertokens.Config
	// MergeGroupCancels is DISPATCH_MERGE_GROUP_CANCELS, the repositories and workflow files the
	// merge-group cancel acts on (mergeGroupCancels); empty turns the cancel off, and builds no
	// cancel App client (mergeGroupCancelClient). It is apart from MergeWindowRepos.
	MergeGroupCancels []mergecancel.Entry
	// CancelApp is the merge-group cancel's own App, the DISPATCH_CANCEL_APP_* settings
	// (cancelApp): set whenever MergeGroupCancels names an entry, and nil where no such setting is.
	CancelApp *auth.AppConfig
	// MergeWindowApprovalCheck is DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and
	// DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID, the approval check whose run by that App is approval
	// in a repository whose rules require it, as the window's evaluator judges
	// (mergeWindowApprovalCheck); Name "" when unset, every repository then in review mode.
	MergeWindowApprovalCheck mergewindow.ApprovalCheck
	IdentityHeader           string
	// IAPAudience is DISPATCH_IAP_AUDIENCE under DISPATCH_IDENTITY=iap: the audience
	// Identity-Aware Proxy signs each request's assertion for, which the assertion's aud must
	// name; empty under any other identity. IAPKeySetURL is where IAP's signing keys are read,
	// oidc.IAPKeySetURL, which no setting changes: a test points it at a key set it serves.
	IAPAudience  string
	IAPKeySetURL string
	// SignInIssuer, SignInClientID and SignInClientSecret, with exactly one of SignInGroup and
	// SignInDomain, configure Google sign-in (DISPATCH_SIGNIN_*): through a Cognito sign-in pool
	// for a group, or with Google directly for a Workspace domain; empty means no sign-in.
	SignInIssuer       string
	SignInClientID     string
	SignInClientSecret string
	SignInGroup        string
	SignInDomain       string
	NATSDisabled       bool
	// NATSReplicas is ENVOY_NATS_REPLICAS, the deployment's replica count for the webhook
	// redelivery bucket (bus.ParseNATSReplicas).
	NATSReplicas     int
	TestHooksEnabled bool
	// SettleDelay is how long a document waits after a live change before it settles, zero for the
	// document service's own default; only DISPATCH_TEST_SETTLE_DELAY, under the test hooks, sets it.
	SettleDelay time.Duration
	// SettlementResumePeriod sets the test cadence of the leased settlement resumer; zero uses
	// the document service's own period.
	SettlementResumePeriod time.Duration
	// StreamKeepPeriod sets the publisher's keeper cadence under test hooks. It does not give
	// the publisher stream ownership.
	StreamKeepPeriod time.Duration
	// MarkWait is how long a mark the browser says it wrote is waited for before the server
	// answers that the document does not hold it, zero for the document service's own 1 s; only
	// DISPATCH_TEST_MARK_WAIT, under the test hooks, sets it.
	MarkWait time.Duration
	// UnrecordedMarkTTL is how long a mark no row records is kept before the settlement sweep
	// expires it, zero for the document service's own minute; only
	// DISPATCH_TEST_UNRECORDED_MARK_TTL, under the test hooks, sets it.
	UnrecordedMarkTTL time.Duration
	// RoomQueryDeadline replaces the room queries' latency budget, on the queries this process asks
	// and on the flushes it answers, with a test's give-up moment (docs.Deps.RoomQueryDeadline). Its
	// zero value keeps the budget. Only DISPATCH_TEST_ROOM_QUERY_DEADLINE, under the test hooks,
	// sets it.
	RoomQueryDeadline clock.Deadline
	// RouteRosterTTL is how long a stored listener answer serves issue reads' route_status, zero
	// for the server's own five seconds; only DISPATCH_TEST_ROUTE_ROSTER_TTL, under the test hooks,
	// sets it.
	RouteRosterTTL time.Duration
	// CredentialCheck is how often a document socket and a live socket resolve their caller
	// again, zero for the server's own one second; only DISPATCH_TEST_CREDENTIAL_CHECK, under the
	// test hooks, sets it, so a test can show what a longer check leaves open.
	CredentialCheck time.Duration
	// ListenerTakeoverWindow is how long a sender keeps trying a listener that is being replaced,
	// zero for the server's own twelve seconds; only DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW, under
	// the test hooks, sets it.
	ListenerTakeoverWindow time.Duration
	// DefineBound is how long one Define may run, zero for the server's own 150 seconds
	// (api.DefineBound); only DISPATCH_TEST_DEFINE_BOUND, under the test hooks, sets it, and only
	// shorter.
	DefineBound time.Duration
	// GoingFrozenSearch is the card's frozen seeding search (api.Deps.GoingFrozenSearch), nil for
	// none; only DISPATCH_TEST_GOING_FROZEN_SEARCH, under the test hooks, sets it.
	GoingFrozenSearch *api.GoingFrozenSearch
	// HorizonStallAfter is how long a pending event-horizon observation waits before the process
	// logs its stall warning, and HorizonWarnEvery how often every event-horizon warning repeats
	// - that stall warning, the failed-observation warning and the failed-persist warning - both
	// zero for the horizon's own five and thirty seconds; only DISPATCH_TEST_HORIZON_STALL_AFTER
	// and DISPATCH_TEST_HORIZON_WARN_EVERY, under the test hooks, set them, since a test whose
	// wait keys on the stall warning cannot sit out either.
	HorizonStallAfter time.Duration
	HorizonWarnEvery  time.Duration
	// EditNoticeQuiet is how long a document stays quiet after a person's last settled version
	// before its edit notice goes, zero for the document service's own 30 s; only
	// DISPATCH_TEST_EDIT_NOTICE_QUIET, under the test hooks, sets it.
	EditNoticeQuiet time.Duration
	// CIReconcileInterval is how often the CI reconcile pass runs, zero for cireconcile.Interval's
	// five minutes; only DISPATCH_TEST_CI_RECONCILE_INTERVAL, under the test hooks, sets it, since
	// no process-level test can wait five minutes for a pass.
	CIReconcileInterval time.Duration
	// CIReconcileAtStart makes the CI reconcile loop tick at startup instead of waiting one
	// interval. Only DISPATCH_TEST_CI_RECONCILE_AT_START=1, under the test hooks, sets it.
	CIReconcileAtStart bool
	// CIReconcilePassDeadline replaces each pass's interval bound with a test's give-up moment
	// (cireconcile.Reconciler.PassDeadline). Its zero value keeps the interval bound.
	// Only DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE, under the test hooks, sets it.
	// The loop's period stays CIReconcileInterval, even when a test allows a longer pass.
	CIReconcilePassDeadline clock.Deadline
	// IntakeTakeDeadline replaces the bounds of each try the delivery and Legion state intakes make
	// to take their durables, the hold's read and take (intakeHoldRenew) and the step before a
	// take-over (takeOverCallTimeout), each from the try's start, with a test's give-up moment
	// (delivery.WithTakeDeadline). Its zero value keeps production's bounds. Only
	// DISPATCH_TEST_INTAKE_TAKE_DEADLINE, under the test hooks, sets it.
	IntakeTakeDeadline clock.Deadline
	// DeliveryShortHolds selects the shorter delivery hold schedule in subprocess tests only.
	DeliveryShortHolds bool
	// RedeliveryInterval is how often the webhook redelivery sweep runs, zero for
	// redeliver.Interval's two minutes; only DISPATCH_TEST_REDELIVERY_INTERVAL, under the test
	// hooks, sets it, since no process-level test can wait two minutes for a sweep.
	RedeliveryInterval time.Duration
	// DeliveryReconcileInterval is how often the delivery reconcile pass runs, zero for
	// delivery.ReconcileInterval's five minutes; only DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL,
	// under the test hooks, sets it, since no end-to-end test can wait five minutes for a pass.
	DeliveryReconcileInterval time.Duration
	// ParentPullRequestReadEvery is how long the delivery reconcile leaves an open pull request of
	// a fork's parent after its last read, zero for delivery.ParentPullRequestReadEvery's hour; only
	// DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY, under the test hooks, sets it, since no
	// end-to-end test can wait an hour for a read.
	ParentPullRequestReadEvery time.Duration
	// MaintenanceSweepInterval is how often the maintenance sweep runs - the Idempotency-Keys and
	// spent DPoP proofs past their windows, and the deliveries a process that died left owed -
	// zero for api.MaintenanceSweepInterval's minute; only
	// DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL, under the test hooks, sets it, since no
	// process-level test can wait a minute for a pass.
	MaintenanceSweepInterval time.Duration
	// HNSWFreezeThreshold and HNSWFreezeInterval are absolute age and cadence overrides
	// for process proofs under DISPATCH_TEST_HOOKS. Zero keeps the production policy.
	HNSWFreezeThreshold int64
	HNSWFreezeInterval  time.Duration
	// ProcessHeartbeat is how often this process stamps its row in the registry of live server
	// processes, zero for processes.HeartbeatInterval; only
	// DISPATCH_TEST_PROCESS_HEARTBEAT, under the test hooks, sets it, and processes.LiveWindow
	// keeps its ratio of three beats to it, since no process-level test can wait a live window
	// and a heartbeat for a refusal to stand.
	ProcessHeartbeat time.Duration
	// SearchFillReadTimeout is the client's own deadline on each read of the keyword fill's
	// deferral line (searchFillTableHoldsRow), zero for the one searchFillBounds gives, four seconds
	// past the statement timeout; only DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT, under the test hooks,
	// sets it, so an end-to-end test can stage it past its run and leave each read to Postgres's own
	// timeouts, however slowly a loaded machine dials. resolveBootConfig refuses one that is not
	// past the statement timeout, so no setting orders the client's deadline before Postgres's.
	SearchFillReadTimeout time.Duration
	// CoverageFillTimeout bounds the whole fill of the search coverage counts in place of
	// embedqueue's own, zero for that; only DISPATCH_TEST_COVERAGE_FILL_TIMEOUT, under the test
	// hooks, sets it, so a test sees a fill reach its timeout without waiting a deployment's out.
	CoverageFillTimeout time.Duration
	// CoverageFillBackoff replaces embedqueue's initial 10 s retry bound so a test can see a
	// failed fill retried promptly. Zero keeps the default. Only DISPATCH_TEST_COVERAGE_FILL_BACKOFF,
	// under the test hooks, sets it.
	CoverageFillBackoff time.Duration
	// CoverageStatementTimeout bounds the search coverage route's statement in place of
	// embedqueue's 10 s, zero for that; only DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT, under the
	// test hooks, sets it, so a test sees the route's 503 SEARCH_COVERAGE_TIMEOUT at once.
	CoverageStatementTimeout time.Duration
	// CoverageFillFailures is how many fills of the search coverage counts fail before their first
	// statement, zero for none; only DISPATCH_TEST_COVERAGE_FILL_FAILURES, under the test hooks,
	// sets it, so a test sees a failed fill logged and tried again.
	CoverageFillFailures int
	// SearchFillLockTimeout is the lock timeout of each read the keyword fill's deferral line makes
	// at boot (searchFillTableRows), zero for searchFillTableLockTimeout's five seconds; the
	// statement timeout and the client's deadline keep their margins past it (searchFillBounds).
	// Only DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT, under the test hooks, sets it, since a test whose
	// boot meets a locked or a slow table waits each bound out; resolveBootConfig refuses one below
	// searchFillTableLockTimeoutFloor.
	SearchFillLockTimeout time.Duration
	// BootRepairRetry overrides the wait between boot repair attempts only under test hooks.
	BootRepairRetry time.Duration
	// SearchFillStandbyRetry replaces the keyword fill's interval between tries for its hold.
	// Zero keeps the default of 10 s. Only DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY, under the
	// test hooks, sets it, so an end-to-end test can watch for an unexpected fill over several retries.
	SearchFillStandbyRetry time.Duration
	// SearchFillShortHold is the shorter keyword-fill hold used in subprocess failover tests.
	// Only DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD, under the test hooks, sets it.
	SearchFillShortHold bool
	// SearchIndexBackground has a step-off boot and envoy-dispatch migrate read search_items as
	// larger than the store's bound (store.LargeTableBytes), whatever its size, so they leave the
	// search indexes to the serving process's background task (buildSearchIndexesWhereSmall). Only
	// DISPATCH_TEST_SEARCH_INDEX_BACKGROUND=1, under the test hooks, sets it, since no test can
	// afford a table of that size.
	SearchIndexBackground bool
	// SearchIndexRetry replaces the background build's interval between tries
	// (api.SearchIndexBuildRetry, a minute), zero for that. Only DISPATCH_TEST_SEARCH_INDEX_RETRY,
	// under the test hooks, sets it, so a test whose held key keeps the build waiting sees it try
	// again soon after the key is free; resolveBootConfig refuses one longer than a minute.
	SearchIndexRetry time.Duration
	// LargeTableBytes replaces store.LargeTableBytes as the store's bound (store.WithLargeTableBytes),
	// zero for that: above it the migration runner records a marked index build as owed, and the boot
	// leaves the search indexes to the background. Only DISPATCH_TEST_LARGE_TABLE_BYTES, under the
	// test hooks, sets it, so a test's table of a few rows reads as large.
	LargeTableBytes int64
	// ExtraMigrations is the directory whose migrations the store joins to the ones this binary embeds
	// (store.WithExtraMigrations), empty for none. Only DISPATCH_TEST_MIGRATIONS, under the test
	// hooks, sets it, so a test process applies and owes marked index builds of its own.
	ExtraMigrations string
	// IndexBuildJobOff keeps this process from starting the background job that builds the indexes
	// the migration runner recorded as owed. Only DISPATCH_TEST_INDEX_BUILD_JOB_OFF=1, under the test
	// hooks, sets it, so a test holds an index owed while the process serves.
	IndexBuildJobOff bool
	// IndexBuildRetry replaces the owed index build's pause between rounds (api.OwedIndexBuildRetry,
	// a minute), zero for that. Only DISPATCH_TEST_INDEX_BUILD_RETRY, under the test hooks, sets it,
	// so a test whose held key or lock keeps a round off sees the next round soon after it is free;
	// resolveBootConfig refuses one longer than a minute.
	IndexBuildRetry time.Duration
	// IndexBuildOverdue replaces the age past which the overdue check reports an owed index
	// (api.IndexBuildOverdueAfter, six hours), zero for that. Only DISPATCH_TEST_INDEX_BUILD_OVERDUE,
	// under the test hooks, sets it, so a test sees an index owed for seconds reported;
	// resolveBootConfig refuses one longer than six hours.
	IndexBuildOverdue time.Duration
	// IndexBuildOverdueEvery replaces the overdue check's interval between reads
	// (api.IndexBuildOverdueEvery, an hour), zero for that. Only
	// DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY, under the test hooks, sets it, so a test sees several
	// reads; resolveBootConfig refuses one longer than an hour.
	IndexBuildOverdueEvery time.Duration
	// NoLongerOwedIndexes are indexes, each its schema and name joined by a dot, that the store owes
	// no longer beside store.NoLongerOwedIndexes (store.WithNoLongerOwedIndexes), nil for none. Only
	// DISPATCH_TEST_NO_LONGER_OWED_INDEXES, under the test hooks, sets it, so a test process stops
	// owing a marked build of its own.
	NoLongerOwedIndexes []string
	// HTTPDrain is how long shutdown waits for the requests in flight before the document service
	// settles the documents owed with requests still running, zero for httpDrainBeforeDocuments'
	// eleven seconds; only DISPATCH_TEST_HTTP_DRAIN, under the test hooks, sets it, since a test
	// whose request holds the drain waits all of it out; resolveBootConfig refuses one longer than
	// httpDrainBeforeDocuments, so the document service's budget fits before the exit deadline.
	HTTPDrain time.Duration
	// ShutdownProbe bounds each health probe by which the shutdown learns that the database has
	// stopped answering, zero for production's: store.HealthProbeTimeout's two seconds, and
	// drainPollInterval between two; shutdownProbes turns it into the shutdown's silenceBounds. Only
	// DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT, under the test hooks, sets it, since a test whose
	// database stops answering waits silentProbes probes out before the process exits;
	// resolveBootConfig refuses one longer than store.HealthProbeTimeout, which no probe runs past
	// whatever its context, so the setting can only shorten a probe.
	ShutdownProbe time.Duration
	// SearchFillReleaseTimeout bounds the keyword fill's release of its hold as the process stops
	// (textversions.Config.ReleaseTimeout), zero for the hold's renewal interval, five seconds; only
	// DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT, under the test hooks, sets it, since a test whose
	// database stops answering at shutdown waits the release out. resolveBootConfig refuses one
	// longer than that interval (textversions.MaxReleaseTimeout), so it can only shorten the
	// release.
	SearchFillReleaseTimeout time.Duration
	// RateReadingBeforeReset sets how early the GitHub rate reading aims before a reset.
	// Zero keeps githubrate.BeforeReset; only DISPATCH_TEST_RATE_READING_BEFORE_RESET, under the
	// test hooks, sets it.
	RateReadingBeforeReset time.Duration
	// OIDCDiscoveryRetry replaces the first background wait and the spacing between failed
	// discovery attempts for both issuers. Zero keeps the production defaults. Only
	// DISPATCH_TEST_OIDC_DISCOVERY_RETRY, under the test hooks, sets it.
	OIDCDiscoveryRetry time.Duration
	// ListenerRosterUncached makes every read of the listener's session list ask the listener
	// rather than share the process's five-second copy; only DISPATCH_TEST_ROSTER_UNCACHED=1, under
	// the test hooks, sets it.
	ListenerRosterUncached bool
	// EmbedderOff builds no embedder, whatever DISPATCH_EMBEDDER and the AWS SDK's own variables
	// would have built: meaning search answers keyword-only and the embedding queue does nothing.
	// Only DISPATCH_TEST_EMBEDDER_OFF=1, under the test hooks, sets it.
	EmbedderOff bool
	// CreateStaged makes this process create each element its manifest stages for the next
	// version (pmdoc.CreateStagedForTest); only DISPATCH_TEST_CREATE_STAGED=1, under the test
	// hooks, sets it.
	CreateStaged bool
	// ReconcileAtStart makes the delivery reconcile run one pass as it starts rather than only after
	// its jittered first tick; only DISPATCH_TEST_RECONCILE_AT_START=1, under the test hooks, sets
	// it.
	ReconcileAtStart bool
	// PoolBudget is how many connections this process may open to Postgres in all, which its pools
	// scale to (store.WithPoolBudget), zero for production's sizes; only DISPATCH_TEST_POOL_BUDGET,
	// under the test hooks, sets it, which cmd/dispatch's test harness sets
	// (startDispatchProcessWith).
	PoolBudget int
	// PoolIdle is how long an idle connection in this process's Postgres pools stays open before
	// pgxpool retires it (store.WithMaxConnIdleTime), zero to keep DATABASE_URL's idle time and
	// health-check period, else pgxpool's 30m and 1m; only DISPATCH_TEST_POOL_IDLE, under the test
	// hooks, sets it.
	PoolIdle time.Duration
	// HoldDecisionsStep keeps the server from running any phase of the decisions step
	// (docs.DecisionStep), at boot or on its tick, so a test driver's command entry point makes the
	// first move; only DISPATCH_TEST_HOLD_DECISIONS_STEP=1, under the test hooks, sets it.
	// kept for one release: decisions-step
	HoldDecisionsStep bool
	// DecisionsStepInterval replaces the tick pause only for a test process.
	// kept for one release: decisions-step
	DecisionsStepInterval time.Duration
	// ArchitectureImportAtStart makes the architecture import run one pass as it starts rather than
	// only after its jittered first tick; only DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=1, under
	// the test hooks, sets it.
	ArchitectureImportAtStart bool
	// DeliveryCommit is what every write that makes a delivery does inside its transaction,
	// after its write batch and before its commit: "hold", which logs one line and blocks until
	// the request ends, "rollback", which fails there, and "" for the commit every deployment
	// makes. Only DISPATCH_TEST_DELIVERY_COMMIT, under the test hooks, sets it.
	DeliveryCommit string
	// MergeBotFast gives the merge bot mergebot.FastIntervals in place of a deployment's pauses;
	// only DISPATCH_TEST_MERGE_BOT_FAST=1, under the test hooks, sets it.
	MergeBotFast bool
	// OIDCIssuers and OIDCAudience configure verification of projected service-account tokens:
	// DISPATCH_OIDC_ISSUER's issuers (oidc.ParseNamedIssuers), one with no name for a bare issuer
	// URL, and DISPATCH_OIDC_AUDIENCE. Both set or neither; none means no verifier.
	OIDCIssuers  []oidc.NamedIssuer
	OIDCAudience string
	// ProjectRepositoryReaders is DISPATCH_PROJECT_REPOSITORY_READERS, its whitespace-separated
	// entries, each a subject bound to one of OIDCIssuers (serviceSubjects): the verified
	// service-account tokens that read a project's repositories (api.Deps.ProjectRepositoryReaders).
	// Nil, unset or blank, admits none.
	ProjectRepositoryReaders []api.ServiceSubject
	ExclusionRosterReaders   map[string]string
	// AgentSecretsURL is DISPATCH_AGENT_SECRETS_URL, the secrets broker's API; empty means the
	// credential-request feature is off. AgentSecretsTokenFile is
	// DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE, the file holding Dispatch's own projected
	// Kubernetes ServiceAccount token (required when AgentSecretsURL is set). The client reads
	// the current projection when it needs it, not just at boot.
	AgentSecretsURL       string
	AgentSecretsTokenFile string
	// IssueCreateScope is DISPATCH_ISSUE_CREATE_SCOPE=on. Unset or off leaves issue creation
	// unchanged; on requires person or issue-create (api.Deps.IssueCreateScope).
	IssueCreateScope bool
	// OutageIssueProjects is DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS read (outageIssueProjects): the
	// project keys whose proven daemon opens its outage issue while IssueCreateScope is on
	// (api.Deps.OutageIssueProjects); none when unset.
	OutageIssueProjects []string
	// LegionStateTokenDir is DISPATCH_LEGION_STATE_TOKEN_DIR, trimmed: the directory of the
	// read-only bearers the Legion state intake's whole reads present, a file per project key
	// (legion.StartIntake, daemon API contract entry 20261130025255). It is read at each whole
	// read, never here; "" for none, and the reads then present no credential.
	LegionStateTokenDir string
	// LegionStateTokenURLs is DISPATCH_LEGION_STATE_TOKEN_URLS read (statetoken.Parse): the
	// daemon URL each project's read-only bearer is bound to, the only URL a whole read presents it
	// to (legion.StateReaders). Nil for none: a read that finds a bearer then presents it nowhere.
	LegionStateTokenURLs map[string]string
	// ProofOrigins is DISPATCH_PROOF_ORIGINS read (proofOriginEntries): the origins Dispatch is
	// reached at beside DISPATCH_SERVER_URL's, each written scheme://host, which a broker token's
	// proof may name in its 'htu' (proofOrigins). Empty, unset, adds none.
	ProofOrigins []string
	// ServedOrigins is DISPATCH_SERVED_ORIGINS, the other addresses the server serves beside the
	// canonical origin, and FormerOrigins is DISPATCH_FORMER_ORIGINS, the addresses it served
	// before, each entry as weborigin.Parse returns it; nil for none (parseOriginList,
	// checkServedOrigins). The router answers by both (routes.AppContextOptions), every reader of a
	// dashboard link reads a link at either as a reference (text.ServerOrigins: the document
	// service, the API, the form of The Spec, rebuild-refs and the backfill commands), and the
	// broker token check takes each served address as an origin a proof may name
	// (brokerTokenVerifier, proofOrigins).
	ServedOrigins []string
	FormerOrigins []string
	// ConversationFrameOrigins is DISPATCH_CONVERSATION_FRAME_ORIGINS, the https origins that may
	// frame an issue's conversation page, each as weborigin.Parse returns it; nil for none, which
	// leaves that page with no frame protection (parseConversationFrameOrigins,
	// checkConversationFrameOrigins). The router renders it (routes.AppContextOptions); every other
	// page refuses every frame whatever it holds.
	ConversationFrameOrigins []string
	// TrustedProxyRanges is DISPATCH_TRUSTED_PROXY_RANGES, the proxies whose X-Forwarded-For
	// Dispatch trusts (parseTrustedProxyRanges): the caller address the router resolves for every
	// request is read under them (routes.AppContextOptions, auth.ResolveForwardedAddress), which
	// the access log, the previous-token line and the broker token check's bucket key on
	// (auth.ForwardedAddress). nil when unset, which trusts none.
	TrustedProxyRanges []netip.Prefix
	// FileStoreBucket is DISPATCH_FILE_STORE_BUCKET: the bucket uploaded files are stored in,
	// gs://<bucket> for Cloud Storage or an S3 bucket's name (files.Open). Empty keeps them in
	// Postgres.
	FileStoreBucket string
	// LargeFileStorage is DISPATCH_LARGE_FILE_STORAGE: where the deployment keeps a file larger
	// than an upload may be, which the refusal of such an upload names (api.Deps.LargeFileStorage).
	// Empty names none.
	LargeFileStorage string
	// ListenAddr is the address the server serves on: the inherited socket's own address with
	// DISPATCH_LISTEN_FD, else the one main binds, from DISPATCH_LISTEN_HOST and DISPATCH_PORT
	// (listenAddress). The dev sign-in fence checks this value, so what it checks is what serves.
	ListenAddr string
	// ListenSocket is the listening socket DISPATCH_LISTEN_FD names, inspected but not yet
	// adopted: main serves on it in place of binding ListenAddr. Nil when the variable is unset.
	ListenSocket *listenfd.Socket
	// PprofAddr is where the profiling listener binds, 127.0.0.1 and DISPATCH_PPROF_PORT
	// (pprofAddress); empty, nothing listens.
	PprofAddr string
	// MaxLiveRooms and MaxDocConnections are DISPATCH_MAX_LIVE_ROOMS and
	// DISPATCH_MAX_DOC_CONNECTIONS, the document service's room and connection caps; zero, unset,
	// is the service's own default.
	MaxLiveRooms      int
	MaxDocConnections int
	// DevSignIn (DISPATCH_DEV_SIGNIN=1) mounts GET /auth/_dev/signin behind the dev sign-in
	// fence; the signing key is then per process, or derived from DevSignInSharedKey.
	DevSignIn bool
	// DevSignInSharedKey is DISPATCH_DEV_SIGNIN_SHARED_KEY: under dev sign-in, the secret every
	// process of one local harness derives its cookie key from (sessionSigningKey), so they
	// accept each other's cookies. resolveBootConfig refuses it without dev sign-in.
	DevSignInSharedKey string
	// WebDist is DISPATCH_WEB_DIST: the dashboard directory to serve, or empty to find it from
	// the binary (defaultWebDistDir).
	WebDist string
	// RUM holds the dashboard settings and the server-only intake origin, nil when RUM is off.
	RUM *routes.RUMConfig
	// APIV1End is DISPATCH_API_V1_END, the instant /api/v1 ends, which the router holds the
	// /api/v1 paths to (routes.AppContextOptions.APIV1End); zero, unset, is no end.
	APIV1End time.Time
	// SigningKey is DISPATCH_SIGNING_KEY: the session cookie keys, the current one first, or the
	// empty set to keep one key in the data dir (sessionSigningKey).
	SigningKey auth.SigningKeys
	// InsecureCookie (DISPATCH_INSECURE_COOKIE set to anything) drops Secure from every cookie.
	InsecureCookie bool
	// EnvoyToken is ENVOY_TOKEN, the bearer every Envoy listener call sends.
	EnvoyToken string
	// EnvoyAccountTokenFile is ENVOY_ACCOUNT_TOKEN_FILE, the file holding Dispatch's own projected
	// Kubernetes service-account token for the listener's audience, which every listener call
	// reads and presents in EnvoyToken's place. The file is read by the listener client on each
	// call, never here: a projected token rotates.
	EnvoyAccountTokenFile string
	// EnvoyGoogleAudience is ENVOY_ACCOUNT_GOOGLE_AUDIENCE: on Google Cloud, the audience of the
	// identity token the metadata server mints for Dispatch's machine's service account, which
	// every listener call presents in EnvoyToken's place (envoy.WithGoogleIdentity); the listener's
	// ENVOY_OIDC_GOOGLE_AUDIENCE. At most one of it and EnvoyAccountTokenFile is set.
	EnvoyGoogleAudience string
	// EnvoyCallDeadline ends every listener call at a test's give-up moment in place of
	// envoy.CallWindow after the call began (envoy.WithCallDeadline). Its zero value keeps the
	// window. Only DISPATCH_TEST_ENVOY_CALL_DEADLINE, under the test hooks, sets it.
	EnvoyCallDeadline clock.Deadline
	// RoleHolderWindows are the session windows a role route's holder is judged by
	// (ENVOY_SESSION_LIVE_WINDOW and ENVOY_SESSION_GONE_HORIZON, roleHolderWindows): what the
	// outbox's reader of the role and session buckets carries (roles.NewBuckets).
	RoleHolderWindows roles.Windows
	// SearchFillOff is DISPATCH_SEARCH_FILL=off: this process does not start the keyword fill
	// (textversions.Run), so it takes no hold and writes no row of search_text_versions or its
	// cursor. Unset or on, it starts the fill.
	SearchFillOff bool
	// TextTreeFillOff is DISPATCH_TEXT_TREE_FILL=off: this process does not start the display tree
	// fill (texttreefill.Run), so it takes no lease of the fill's, stores no tree of the fill's,
	// drops no version and moves no cursor. Unset or on, it starts the fill.
	TextTreeFillOff bool
	// SearchHedgeAfter is DISPATCH_SEARCH_HEDGE_AFTER (searchHedgeAfter): how long a search of the
	// present lets its meaning statement run before it starts its keyword statement beside it
	// (api.Deps.SearchHedgeAfter). Zero, unset, is no hedge.
	SearchHedgeAfter time.Duration
	// MeaningVectorsFillPacing holds DISPATCH_MEANING_FILL_DUTY and
	// DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND for the background meaning vector fill.
	MeaningVectorsFillPacing api.MeaningVectorsPacing
	// Embedder is where meaning search embeds text (DISPATCH_EMBEDDER and DISPATCH_AZURE_*),
	// checked whole; newEmbedder builds its client.
	Embedder embedderConfig
	// Decision is the separate provider for typed command-bar decisions.
	Decision decisionConfig
	// Writing is Rewrite and Define (DISPATCH_REVIEWER_RULES, the DISPATCH_REWRITE_DEFINE_MODEL_*
	// settings and DISPATCH_MODEL_DEPLOYMENT_QUOTAS), the command bar's model group
	// (DISPATCH_COMMAND_BAR_MODEL_*), and a test process's stand-in model and test models
	// (DISPATCH_TEST_MODEL_URL and DISPATCH_TEST_MODELS*), checked whole; a command bar group left
	// unset is no model configured, which the server says at boot rather than refusing to start.
	Writing writingSettings
	// ClickHouse is the event store's ClickHouse (DISPATCH_CLICKHOUSE_*, clickHouseConfig): no URL
	// for none, and otherwise the login its migrations run as.
	ClickHouse telemetry.Config
}

// resolveBootConfig is the server's configuration from what the settings table read (env),
// checked before anything connects. It holds the settings main hands on as values; three groups
// reach their readers from env instead, through the table's lookup: the GitHub App credentials
// (loadAppCredentials), the envoy.json overrides (loadEnvoyConfig) and NATS's reach and nkey (the
// bus connects). A new setting goes wherever its reader takes it, and always into the table.
// A variable a release removed (removedSettings) refuses startup before anything else is read.
// A retired setting warns without refusing the start (retiredSettings).
//
// It reads in three stages, in this order, collecting each refusal in problems: collectBootCore,
// then collectBootTestSettings, which reads the core's TestHooksEnabled, then collectBootFeatures,
// which reads the core's listen, database, signing-key, NATS, test-hook and sign-in settings.
// With problems.firstOnly, as the boot reads it, collectBootConfig stops at the first refusal;
// config check reads every one.
func resolveBootConfig(env settingValues) (bootConfig, error) {
	if err := refuseRemovedSettings(env); err != nil {
		return bootConfig{}, err
	}
	warnRetiredSettings(env)
	problems := settingProblems{logger: slog.Default(), firstOnly: true}
	boot := collectBootConfig(env, &problems)
	if err := problems.first(); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func collectBootConfig(env settingValues, problems *settingProblems) bootConfig {
	boot := collectBootCore(env, problems)
	if problems.stop() {
		return boot
	}
	boot = collectBootTestSettings(env, boot, problems)
	if problems.stop() {
		return boot
	}
	return collectBootFeatures(env, boot, problems)
}
