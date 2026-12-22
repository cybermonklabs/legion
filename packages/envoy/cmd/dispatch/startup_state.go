package main

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

	ctx    context.Context
	cancel context.CancelFunc

	natsClient     *bus.Client
	presence       *streamPresence
	agentStream    agentstream.Source
	agentPublisher api.AgentPublisher

	database           *store.Store
	mergeWindow        []string
	approvalCheck      mergewindow.ApprovalCheck
	mergeableReadSince time.Time
	attributor         *delivery.Attributor
	webDistDir         string
	dashboardBuild     dashboard.Published
	fileStore          files.Store
	// searchIndexesInBackground is that openDatabase left the search indexes to the background
	// task, which startStoreLoops starts (buildSearchIndexesAtBoot).
	searchIndexesInBackground bool

	signIn          *oidc.CodeFlow
	people          *peoplestore.PgPeopleStore
	signingKey      auth.SigningKeys
	sessions        *peoplestore.PgSessionStore
	requestIdentity identity.Identity
	broker          *events.Broker
	documentService *docs.Service
	specForm        api.SpecForm
	decisionStep    *docs.DecisionStep
	serviceTokens   *oidc.VerifierSet
	embedder        embed.Embedder
	gitHubCalls     *githubrate.Counter
	answersLatency  *sessionanswers.Latency
	built           routes.AppContextOptions
	// met is the registry /metrics serves, built in prepareStartup before any NATS client starts
	// (dispatchMetrics).
	met *metrics.Registry
	// intakeCounts is where the delivery intakes and the Legion state intake count each
	// acknowledgement they send their durables, registered on met (dispatchMetrics).
	intakeCounts *delivery.IntakeCounts
	// apiBank is the process's one JetStream API bank, registered on met beside the process's one
	// lifetime (dispatchMetrics): the publisher and every intake client take it in their connect
	// options, so the first request a background connect sends counts too.
	apiBank *bus.JetStreamAPIBank
	// publishes counts the outbox's logical publications, native records and retries, on met
	// (dispatchMetrics).
	publishes *bus.Publishes

	leaseCallers *store.LeaseCallers
	leases       startupLeases
	appCtx       *routes.AppContext

	outboxPublisher   *outbox.Outbox
	outboxStopped     chan struct{}
	postSystemMessage atomic.Pointer[func(context.Context, model.Actor, model.SystemMessage) (string, error)]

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
	waitCancel       func()
	exitAfterIntakes func()
	announcer        *startup.Announcer
	background       api.Background
	routesHandler    http.Handler
	serving          chan struct{}
	// exitDeadline is serveUntilStopped's exit deadline, zero until serving stops.
	exitDeadline time.Time
}

// dispatchMetrics is the registry /metrics serves (dispatchHandler), built whether or not NATS is
// configured, in prepareStartup, before connectMessageBus starts the first NATS client: the probe
// answers from the moment the server does, and a process with no bus simply leaves the outbox's
// counter at zero. The API adds the gauges of the mention sends it holds behind an earlier event
// to it (api.Deps.Metrics), and the outbox those of its fallback copies. It holds the
// question-blocks cache's gauges, and the counts of the acknowledgements the intakes send their
// durables (delivery.IntakeCounts: envoy_service_durable_acknowledgements_total and
// envoy_dispatch_intake_give_ups_total), which it answers for startDelivery to hand the intakes.
// It holds the process's one lifetime and JetStream API bank too (processAPIBank), which it
// answers for the publisher and every intake client to take in their connect options.
// Its fourth return is the logical-publication counters registered on met (bus.NewPublishes),
// which startOutbox hands to the process's outbox.
func dispatchMetrics() (*metrics.Registry, *delivery.IntakeCounts, *bus.JetStreamAPIBank, *bus.Publishes) {
	met := metrics.New()
	met.NewGaugeFunc("envoy_dispatch_question_blocks_cache_entries", "Number of cached (document, version) entries in the question-blocks cache", func() int64 {
		entries, _ := refs.DefaultQuestionBlocksCache().Stats()
		return int64(entries)
	})
	met.NewGaugeFunc("envoy_dispatch_question_blocks_cache_bytes", "Estimated bytes held in the question-blocks cache", func() int64 {
		_, approxBytes := refs.DefaultQuestionBlocksCache().Stats()
		return approxBytes
	})
	return met, delivery.NewIntakeCounts(met), processAPIBank(met), bus.NewPublishes(met)
}

// processAPIBank registers on met the process's one lifetime (metrics.RegisterProcessLifetime)
// and the JetStream API bank whose cuts read it, and answers the bank. Each Dispatch process
// makes it once, before any of its NATS clients can send a request: the server in
// dispatchMetrics and redeliver-webhooks in redeliveryMetrics.
func processAPIBank(met *metrics.Registry) *bus.JetStreamAPIBank {
	process := metrics.NewProcessIdentity()
	metrics.RegisterProcessLifetime(met, process)
	bank := bus.NewJetStreamAPIBank(process)
	bank.Register(met)
	return bank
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
	parentStatusFix         duty.Leases
	legionFacts             duty.Leases
	intake                  delivery.IntakeLeases
	legionIntake            delivery.DurableLeases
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
	keptCounts                                        <-chan struct{}
}
