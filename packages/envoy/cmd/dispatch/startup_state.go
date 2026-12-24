//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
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

	signals     context.Context
	stopSignals context.CancelFunc
	// lines is the stop window of the process's Log (eventline.StopWindow), which a signal opens at
	// the runtime's kill (killAfter) and any other stop at the cancel that ends ctx (cancel, which
	// calls Begin first); grace is how long after a signal the kill comes: stopGrace, or a test
	// build's stopGraceBuild.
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
	intakeLimits delivery.IntakeLimits
	// githubRateFirstAfter is how long after its start the github_rate pass first runs, which a
	// test build sets (githubRateFirstAfterBuild); zero, production's, runs it at the next whole
	// minute.
	githubRateFirstAfter      time.Duration
	webDistDir                string
	release                   readiness.Build
	dashboardEntry            string
	releaseEnv                releasePassEnv
	fileStore                 files.Store
	searchIndexesInBackground bool

	signIn                 *oidc.CodeFlow
	people                 *peoplestore.PgPeopleStore
	signingKey             auth.SigningKeys
	sessions               *peoplestore.PgSessionStore
	requestIdentity        identity.Identity
	identityCache          *identity.Cache
	broker                 *events.Broker
	documentService        *docs.Service
	specForm               api.SpecForm
	decisionStep           *docs.DecisionStep
	serviceTokens          *oidc.VerifierSet
	embedder               embed.Embedder
	gitHubCalls            *githubrate.Counter
	githubRatePublications *metrics.Counter
	answersLatency         *sessionanswers.Latency
	built                  routes.AppContextOptions
	met                    *metrics.Registry
	shares                 *accesslog.Shares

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
	ciPollingAvailable     bool
	ciPollingActive        atomic.Bool
	windowRecords          delivery.CIRecords
	windowReconcileRecords delivery.CIRecords
	reconcile              *delivery.Reconcile

	waitIntakes      func()
	waitFill         func()
	waitCounts       func()
	waitPush         func()
	waitShares       func()
	waitCancel       func()
	stopGitHubRate   func()
	exitAfterIntakes func()
	announcer        *startup.Announcer
	background       api.Background
	routesHandler    http.Handler
	serving          chan struct{}
	exitDeadline     time.Time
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
	pushSender              *pgxpool.Pool
}

type startupWakes struct {
	embeddings, settings, legionSettings, gitHubReads <-chan struct{}
	ciServing                                         <-chan struct{}
	gitHubAuthority                                   <-chan struct{}
	excerpts, editNotices, events, checkStates        <-chan struct{}
	blockIndexTest                                    <-chan struct{}
	factsEvents, factsState, factsChanges             <-chan struct{}
	factsWorkflow                                     *legionfacts.WorkflowSignals
	schema                                            <-chan struct{}
	windowRefresh                                     <-chan struct{}
	mergeWindow                                       []<-chan struct{}
	mergeGroupCancel                                  <-chan struct{}
	deployFanOut                                      <-chan struct{}
	textVersionsEvents, textVersionsReleased          <-chan struct{}
	pushEvents, pushReleased                          <-chan struct{}
	searchItemsEvents                                 <-chan struct{}
	taskProgressOwed, taskProgressMembership          <-chan struct{}
	announcerMembership, announcerAnnounced           <-chan struct{}
	privateProjects, eventStore                       <-chan struct{}
	keptCounts                                        <-chan struct{}
}
