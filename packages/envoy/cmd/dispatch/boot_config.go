//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
package main

import (
	"log/slog"
	"net/netip"
	"time"

	"github.com/sjawhar/envoy/clock"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenfd"
)

// bootConfig holds the settings the whole server reads and one embedded part for each module. A
// module's new setting belongs to its part, in boot_config_<module>.go, so independent work does
// not converge on this declaration.
type bootConfig struct {
	DatabaseURL              string
	Roles                    dispatchroles.Set
	PoolSizes                store.PoolSizes
	ConnectionBudget         connectionBudget
	MigrateStep              bool
	EnvoyURL                 string
	NATSDisabled             bool
	NATSReplicas             int
	TestHooksEnabled         bool
	ExtraLeaseCaller         string
	TestCutoverHoldDirectory string
	StreamKeepPeriod         time.Duration
	RouteRosterTTL           time.Duration
	CredentialCheck          time.Duration
	ListenerTakeoverWindow   time.Duration
	HorizonStallAfter        time.Duration
	HorizonWarnEvery         time.Duration
	IntakeTakeDeadline       clock.Deadline
	SafeDeleteHooks          *safedeletehooks.Switches
	LeaseInterval            time.Duration
	MaintenanceSweepInterval time.Duration
	ProcessHeartbeat         time.Duration
	BootRepairRetry          time.Duration
	HTTPDrain                time.Duration
	ShutdownProbe            time.Duration
	ListenerRosterUncached   bool
	PoolBudget               int
	PoolIdle                 time.Duration
	MigrateWaitOnce          bool
	DeliveryCommit           string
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
	hnswFreezeBootConfig
	textversionsBootConfig
	embedqueueBootConfig
	searchBootConfig
	architectureBootConfig
	legionBootConfig
	goingBootConfig
	telemetryBootConfig
	agentsBootConfig
	storeBootConfig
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
