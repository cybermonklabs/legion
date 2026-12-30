//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7180
package main

import (
	"log/slog"
	"net/netip"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenfd"
)

type bootConfig struct {
	DatabaseURL                   string
	Roles                         dispatchroles.Set
	PoolSizes                     store.PoolSizes
	ConnectionBudget              connectionBudget
	MigrateStep                   bool
	AgentTokens                   *auth.SharedAgentTokens
	ProjectOwnerFallback          string
	Admins                        []string
	AccessAccounts                []core.ServiceSubject
	PrivacyStores                 core.PrivacyStores
	ParentStatusRuleProjects      []string
	NewIssueLabel                 string
	NewIssueSession               string
	SpecRoots                     string
	EnvoyURL                      string
	GitHubAPIBase                 string
	ResultsGitHubTokenSource      githubapp.RepositoryTokenSource
	ResultsGitHubRepository       string
	GitHubLink                    routes.GitHubLink
	VerdictAppID                  string
	RedeliveryHook                string
	ClosePullRequests             bool
	MergeWindowRepos              []string
	MergeWindowWorkerURL          string
	MergeWindowContentsTokens     githubapp.RepositoryTokenSource
	MergeWindowQueueCaps          mergewindow.QueueCaps
	MergeWindowCIGate             []string
	MergeBotModes                 mergebot.Modes
	MergeBotGroupSizes            mergebot.GroupSizes
	MergeBotStacks                mergebot.Stacks
	MergeBotBroker                brokertokens.Config
	MergeGroupCancels             []mergecancel.Entry
	CancelApp                     *auth.AppConfig
	MergeWindowApprovalCheck      mergewindow.ApprovalCheck
	IdentityHeader                string
	IAPAudience                   string
	IAPKeySetURL                  string
	SignInIssuer                  string
	SignInClientID                string
	SignInClientSecret            string
	SignInGroup                   string
	SignInDomain                  string
	NATSDisabled                  bool
	NATSReplicas                  int
	MachineID                     string
	TestHooksEnabled              bool
	ExtraLeaseCaller              string
	BlockIndexTestWake            bool
	SettleDelay                   time.Duration
	SettlementResumePeriod        time.Duration
	StreamKeepPeriod              time.Duration
	MarkWait                      time.Duration
	UnrecordedMarkTTL             time.Duration
	RoomQueryDeadline             clock.Deadline
	StoreDeliveryLimit            time.Duration
	RouteRosterTTL                time.Duration
	CredentialCheck               time.Duration
	ListenerTakeoverWindow        time.Duration
	DefineBound                   time.Duration
	GoingFrozenSearch             *core.GoingFrozenSearch
	HorizonStallAfter             time.Duration
	HorizonWarnEvery              time.Duration
	EditNoticeQuiet               time.Duration
	MigrateTestRetryBudget        time.Duration
	CIReconcileInterval           time.Duration
	CIReconcileAtStart            bool
	CIReconcilePassDeadline       clock.Deadline
	DBSampleInterval              time.Duration
	DBSizeInterval                time.Duration
	DBSizeRetry                   time.Duration
	IntakeTakeDeadline            clock.Deadline
	DeliveryShortHolds            bool
	DeliveryStandbyReports        bool
	RedeliveryInterval            time.Duration
	DeliveryReconcileInterval     time.Duration
	LeaseInterval                 time.Duration
	SafeDeleteHooks               *safedeletehooks.Switches
	DeliveryReconcilePassDeadline clock.Deadline
	ParentPullRequestReadEvery    time.Duration
	MaintenanceSweepInterval      time.Duration
	SuggestionOutcomePeriod       time.Duration
	HNSWFreezeThreshold           int64
	HNSWFreezeInterval            time.Duration
	ProcessHeartbeat              time.Duration
	SearchFillReadTimeout         time.Duration
	CoverageStatementTimeout      time.Duration
	SearchFillLockTimeout         time.Duration
	BootRepairRetry               time.Duration
	SearchFillStandbyRetry        time.Duration
	SearchFillShortHold           bool
	SearchIndexBackground         bool
	SearchIndexRetry              time.Duration
	LargeTableBytes               int64
	SmallIndexBuildBudget         time.Duration
	ExtraMigrations               string
	IndexBuildJobOff              bool
	RetiredIndexes                []string
	IndexBuildRetry               time.Duration
	IndexBuildOverdue             time.Duration
	IndexBuildOverdueEvery        time.Duration
	HTTPDrain                     time.Duration
	ShutdownProbe                 time.Duration
	SearchFillReleaseTimeout      time.Duration
	RateReadingBeforeReset        time.Duration
	GitHubRatePublishPeriod       time.Duration
	OIDCDiscoveryRetry            time.Duration
	OIDCGiveUp                    clock.Deadline
	ListenerRosterUncached        bool
	EmbedderOff                   bool
	CreateStaged                  bool
	ReconcileAtStart              bool
	PoolBudget                    int
	PoolIdle                      time.Duration
	MigrateWaitOnce               bool
	// kept for one release: decisions-step
	HoldDecisionsStep bool
	// kept for one release: decisions-step
	DecisionsStepInterval     time.Duration
	VersionPassInterval       time.Duration
	ArchitectureImportAtStart bool
	DeliveryCommit            string
	MergeBotFast              bool
	OIDCIssuers               []oidc.NamedIssuer
	OIDCAudience              string
	ProjectRepositoryReaders  []core.ServiceSubject
	SessionMoveConsumers      []core.ServiceSubject
	ExclusionRosterReaders    map[string]string
	AgentSecretsURL           string
	AgentSecretsTokenFile     string
	IssueCreateScope          bool
	RequireOutsideTaskSession bool
	OutageIssueProjects       []string
	DeployRecorderRows        core.DeployRecorderRows
	LegionStateTokenDir       string
	LegionStateTokenURLs      map[string]string
	ProofOrigins              []string
	ServedOrigins             []string
	FormerOrigins             []string
	Push                      pushSettings
	ConversationFrameOrigins  []string
	TrustedProxyRanges        []netip.Prefix
	FileStoreBucket           string
	LargeFileStorage          string
	ListenAddr                string
	ListenSocket              *listenfd.Socket
	PprofAddr                 string
	MaxLiveRooms              int
	MaxDocConnections         int
	OutboxLaneWindow          int
	DevSignIn                 bool
	DevSignInSharedKey        string
	WebDist                   string
	RUM                       *routes.RUMConfig
	APIV1End                  time.Time
	SigningKey                auth.SigningKeys
	InsecureCookie            bool
	EnvoyToken                string
	EnvoyAccountTokenFile     string
	EnvoyGoogleAudience       string
	EnvoyCallDeadline         clock.Deadline
	RoleHolderWindows         roles.Windows
	SearchFillOff             bool
	TextTreeFillOff           bool
	VersionPassOff            bool
	SearchHedgeAfter          time.Duration
	IssueStreamBound          time.Duration
	SearchAddedIssues         bool
	MeaningVectorsFillPacing  api.MeaningVectorsPacing
	SearchCoverageWindow      embedqueue.CoverageWindow
	Embedder                  embedderConfig
	Decision                  decisionConfig
	Writing                   writingSettings
	ClickHouse                telemetry.Config
	PodView                   podview.Config
}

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
