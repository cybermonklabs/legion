package main

import (
	"context"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/eventline"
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
	// lines is the stop window of the process's Log (eventline.StopWindow), which a signal opens at
	// the runtime's kill (killAfter) and any other stop as it begins (stopBegan); grace is how long
	// after a signal the kill comes: stopGrace, or a test build's stopGraceBuild.
	lines eventline.StopWindow
	grace time.Duration
	// marks are the options of the process's Log, which main starts (startLines) and whose writer
	// it holds where holdLines is set (holdLinesBuild). serveFailure says whether SIGUSR2 closes the
	// served socket (serveFailureBuild).
	marks        []eventline.Option
	holdLines    bool
	serveFailure bool
	ctx          context.Context
	cancel       context.CancelFunc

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

	database           *store.Store
	mergeWindow        []string
	approvalCheck      mergewindow.ApprovalCheck
	mergeableReadSince time.Time
	attributor         *delivery.Attributor
	// intakeLimits is the delivery intake's limits the build's settings lower (buildSettings), the
	// zero value, production's, in every other build.
	intakeLimits   delivery.IntakeLimits
	webDistDir     string
	release        readiness.Build
	dashboardEntry string
	releaseEnv     releasePassEnv
	fileStore      files.Store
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
