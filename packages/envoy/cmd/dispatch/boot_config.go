package main

import (
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/natscred"
)

type bootConfig struct {
	bootTestSettings
	DatabaseURL                   string
	Roles                         dispatchroles.Set
	PoolSizes                     store.PoolSizes
	ConnectionBudget              connectionBudget
	MigrateStep                   bool
	EnvoyURL                      string
	NATSDisabled                  bool
	NATSCredential                natscred.Credential
	NATSSeedRead                  bool
	NATSReplicas                  int
	MachineID                     string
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
	HorizonStallAfter             time.Duration
	HorizonWarnEvery              time.Duration
	EditNoticeQuiet               time.Duration
	CIReconcileInterval           time.Duration
	CIReconcilePassDeadline       clock.Deadline
	DBSampleInterval              time.Duration
	DBSizeInterval                time.Duration
	DBSizeRetry                   time.Duration
	IntakeTakeDeadline            clock.Deadline
	RedeliveryInterval            time.Duration
	DeliveryReconcileInterval     time.Duration
	LeaseInterval                 time.Duration
	DeliveryReconcilePassDeadline clock.Deadline
	ParentPullRequestReadEvery    time.Duration
	MaintenanceSweepInterval      time.Duration
	SuggestionOutcomePeriod       time.Duration
	HNSWFreezeThreshold           int64
	HNSWFreezeInterval            time.Duration
	ProcessHeartbeat              time.Duration
	SearchFillReadTimeout         time.Duration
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
	BootProbe                     time.Duration
	SearchFillReleaseTimeout      time.Duration
	RateReadingBeforeReset        time.Duration
	GitHubRatePublishPeriod       time.Duration
	OIDCDiscoveryRetry            time.Duration
	ListenerRosterUncached        bool
	PoolBudget                    int
	PoolIdle                      time.Duration
	MigrateWaitOnce               bool
	// kept for one release: decisions-step
	DecisionsStepInterval    time.Duration
	VersionPassInterval      time.Duration
	ServedOrigins            []string
	FormerOrigins            []string
	Push                     pushSettings
	ConversationFrameOrigins []string
	TrustedProxyRanges       []netip.Prefix
	FileStoreBucket          string
	LargeFileStorage         string
	ListenAddr               string
	ListenSocket             *listenfd.Socket
	PprofAddr                string
	WebDist                  string
	RUM                      *routes.RUMConfig
	APIV1End                 time.Time
	EnvoyToken               string
	EnvoyAccountTokenFile    string
	EnvoyGoogleAudience      string
	EnvoyCallDeadline        clock.Deadline
	RoleHolderWindows        roles.Windows
	identityBootConfig
	projectsBootConfig
	issuesBootConfig
	deploysBootConfig
	documentsBootConfig
	githubBootConfig
	checksBootConfig
	redeliverBootConfig
	deliveryBootConfig
	docsBootConfig
	apiBootConfig
	textversionsBootConfig
	embedqueueBootConfig
	searchBootConfig
	architectureBootConfig
	legionBootConfig
	goingBootConfig
	telemetryBootConfig
	agentsBootConfig
	InvocationsDeclared bool
	ConversationTreeOff bool
	OutboxLaneWindow    int
	SessionCopyForm     subjectnames.SessionCopyForm

	HoldTimingScale             clock.DurationScale
	maintenanceSweepTimingScale clock.DurationScale
}

func resolveBootConfig(env settingValues) (bootConfig, error) {
	if strings.TrimSpace(env.get("DISPATCH_IDENTITY")) == "iap" {
		return bootConfig{}, identityModeRefusal("iap")
	}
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
