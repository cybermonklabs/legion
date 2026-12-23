//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/pglisten"
)

type startupState struct {
	env         settingValues
	boot        bootConfig
	envoyConfig *config.EnvoyConfig
	serverURL   string
	dataDir     string
	appCfg      *auth.AppConfig

	// signals ends at SIGINT or SIGTERM. ctx, the boot's and the loops' context, ends with it and
	// at every exit of the boot, so only signals says whether a signal stopped the process.
	signals     context.Context
	stopSignals context.CancelFunc
	ctx         context.Context
	cancel      context.CancelFunc

	// In step-on mode (DISPATCH_MIGRATE_STEP=on) listenWhileStarting makes the listener, the
	// server, its request observer and the readiness gate after the publisher's stream check, and
	// serveErr is that server's. In step-off mode serve makes the listener, server and observer;
	// state.gate and state.observer stay nil.
	// registration is this process's row in the registry of live server processes once the
	// registry admitted it: in registerBeforeLoops in step-on mode, in serve in step-off mode.
	listener     net.Listener
	server       *http.Server
	serveErr     <-chan error
	gate         *readinessGate
	observer     *accesslog.Observer
	registration *processes.Registration

	natsClient     *bus.Client
	presence       *streamPresence
	agentStream    agentstream.Source
	agentPublisher api.AgentPublisher

	database *store.Store
	// budget is the test process's connection budget the process's pools open under
	// (DISPATCH_TEST_POOL_BUDGET); the zero Budget, which every deployment runs, opens them at
	// production's sizes.
	budget store.Budget
	// histories is the set of history fills this process has read done, which the cut decorator
	// binds each read at a cut by (openServerStore) and store.RunHistoryGate fills in.
	histories *store.HistoryGate
	// githubLanes are the GitHub GraphQL lanes every GitHub client of the process takes its slots
	// through (ratelimit.New), whose two pools it declares beside the shared pool (openDatabase)
	// and shutdown closes (processPools).
	githubLanes *ratelimit.GraphQLLanes
	// The purpose pools the process declares beside the shared pool (openDatabase), each opened at
	// its first use: the health probe's, the listener pool every LISTEN and dedicated connection is
	// dialled from (listenDial, store.Dedicated), the event horizon's and the lease pool. The
	// delivery relay's and the events outbox's are opened before the outbox is built
	// (openOutboxPools), the relay's served through relayRoute, the shared pool's route to it, and
	// shutdown closes them all (processPools).
	health             *store.HealthProbe
	listen             *store.PurposePool
	horizon            *store.PurposePool
	leasePool          *store.PurposePool
	relayPurpose       *store.PurposePool
	relayRoute         *store.Route
	outboxPurpose      *store.PurposePool
	listenDial         func(ctx context.Context) (*pgx.Conn, error)
	mergeWindow        []string
	approvalCheck      mergewindow.ApprovalCheck
	mergeableReadSince time.Time
	attributor         *delivery.Attributor
	webDistDir         string
	release            readiness.Build
	dashboardEntry     string
	releaseEnv         releasePassEnv
	fileStore          files.Store
	// searchIndexesInBackground is that openDatabase left the search indexes to the background
	// task, which startStoreLoops starts (buildSearchIndexesAtBoot).
	searchIndexesInBackground bool

	signIn          *oidc.CodeFlow
	people          *peoplestore.PgPeopleStore
	signingKey      auth.SigningKeys
	sessions        *peoplestore.PgSessionStore
	requestIdentity identity.Identity
	identityCache   *identity.Cache
	broker          *events.Broker
	documentService *docs.Service
	specForm        api.SpecForm
	decisionStep    *docs.DecisionStep
	serviceTokens   *oidc.VerifierSet
	embedder        embed.Embedder
	gitHubCalls     *githubrate.Counter
	// githubRatePublications counts the github_rate messages the process publishes
	// (githubRatePass).
	githubRatePublications *metrics.Counter
	answersLatency         *sessionanswers.Latency
	built                  routes.AppContextOptions
	met                    *metrics.Registry

	leaseCallers *store.LeaseCallers
	leases       startupLeases
	appCtx       *routes.AppContext

	outboxPublisher *outbox.Outbox
	outboxStopped   chan struct{}

	listenerHub *pglisten.Hub
	wakes       startupWakes
	registered  atomic.Pointer[processes.Registration]

	recordGitHubRead       githubreads.Recorder
	gitHubReadCopy         *githubreads.Copy
	sweeper                *redeliver.Sweeper
	ciReconcileInterval    time.Duration
	ciInstance             *registeredInstance
	reconciler             *cireconcile.Reconciler
	windowRecords          delivery.CIRecords
	windowReconcileRecords delivery.CIRecords
	reconcile              *delivery.Reconcile

	waitIntakes func()
	waitFill    func()
	waitCounts  func()
	// waitCancel waits for the merge-group cancel's worker to stop (startGitHubLoops); only a
	// cancelled ctx stops it.
	waitCancel func()
	// stopGitHubRate stops the rate publisher and waits for its final flush, which ends by the
	// serving exit deadline, before NATS closes.
	stopGitHubRate   func()
	exitAfterIntakes func()
	announcer        *startup.Announcer
	background       api.Background
	routesHandler    http.Handler
	serving          chan struct{}
	// exitDeadline is serveUntilStopped's exit deadline, zero until serving stops.
	exitDeadline time.Time
}

type startupLeases struct {
	settlementResumption    duty.Leases
	searchTermStats         duty.Leases
	referenceExcerpt        duty.Leases
	documentCompaction      duty.Leases
	hnswFreeze              duty.Leases
	editNotices             duty.Leases
	blockIndex              duty.Leases
	refsForms               duty.Leases
	issueAskRepair          duty.Leases
	redeliver               duty.Leases
	ciReconcile             duty.Leases
	windowReconcile         duty.Leases
	mergeWindow             duty.Leases
	ciVerify                duty.Leases
	architectureImport      duty.Leases
	deliveryReconcile       duty.Leases
	maintenanceSweep        duty.Leases
	registryPrune           duty.Leases
	embeddingProjectKeyFill duty.Leases
	meaningVectorsFill      duty.Leases
	searchItemsFill         duty.Leases
	textTreeFill            duty.Leases
	checkStates             duty.Leases
	bootRepairs             duty.Leases
	legionFacts             duty.Leases
	intake                  delivery.IntakeLeases
	legionIntake            delivery.DurableLeases
	ciIntake                delivery.DurableLeases
	textVersions            *pgxpool.Pool
}

type startupWakes struct {
	embeddings, settings, legionSettings, gitHubReads <-chan struct{}
	gitHubAuthority                                   <-chan struct{}
	excerpts, editNotices, events, checkStates        <-chan struct{}
	factsEvents, factsState, factsChanges             <-chan struct{}
	factsWorkflow                                     *legionfacts.WorkflowSignals
	schema                                            <-chan struct{}
	windowRefresh                                     <-chan struct{}
	mergeWindow                                       []<-chan struct{}
	mergeGroupCancel                                  <-chan struct{}
	deployFanOut                                      <-chan struct{}
	textVersionsEvents, textVersionsReleased          <-chan struct{}
	searchItemsEvents                                 <-chan struct{}
	taskProgressOwed, taskProgressMembership          <-chan struct{}
	announcerMembership, announcerAnnounced           <-chan struct{}
	privateProjects                                   <-chan struct{}
	keptCounts                                        <-chan struct{}
}
