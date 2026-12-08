package main

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cireconcile"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/dashboard"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legionfacts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/redeliver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sessionanswers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/startup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/idtoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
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
	agentStream    agentstream.Source
	agentPublisher api.AgentPublisher

	database       *store.Store
	renamePairs    []store.RepoRename
	renamesErr     error
	renames        refs.Renames
	mergeWindow    []string
	approvalCheck  mergewindow.ApprovalCheck
	attributor     *delivery.Attributor
	webDistDir     string
	dashboardBuild dashboard.Published
	fileStore      files.Store

	signIn          *idtoken.CodeFlow
	people          *store.PgPeopleStore
	signingKey      auth.SigningKeys
	sessions        *store.PgSessionStore
	requestIdentity identity.Identity
	broker          *events.Broker
	documentService *docs.Service
	specForm        api.SpecForm
	decisionStep    *docs.DecisionStep
	serviceTokens   *idtoken.LazyVerifier
	embedder        embed.Embedder
	gitHubCalls     *githubrate.Counter
	answersLatency  *sessionanswers.Latency
	built           routes.AppContextOptions
	met             *metrics.Registry

	leaseCallers *store.LeaseCallers
	leases       startupLeases
	appCtx       *routes.AppContext

	outboxPublisher   *outbox.Outbox
	outboxStopped     chan struct{}
	postSystemMessage atomic.Pointer[func(context.Context, model.Actor, model.SystemMessage) (string, error)]

	listenerHub *pglisten.Hub
	wakes       startupWakes
	registered  atomic.Pointer[processes.Registration]

	recordGitHubRead githubreads.Recorder
	gitHubReadCopy   *githubreads.Copy
	sweeper          *redeliver.Sweeper
	ciInstance       *registeredInstance
	reconciler       *cireconcile.Reconciler
	reconcile        *delivery.Reconcile

	waitIntakes      func()
	waitFill         func()
	waitCounts       func()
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
	searchItemsFill         duty.Leases
	textTreeFill            duty.Leases
	parentStatusFix         duty.Leases
	legionFacts             duty.Leases
	intake                  delivery.IntakeLeases
	legionIntake            delivery.DurableLeases
	textVersions            *pgxpool.Pool
}

type startupWakes struct {
	embeddings, settings, legionSettings, gitHubReads <-chan struct{}
	excerpts, editNotices, events                     <-chan struct{}
	factsEvents, factsState, factsChanges             <-chan struct{}
	factsWorkflow                                     *legionfacts.WorkflowSignals
	schema                                            <-chan struct{}
	windowRefresh                                     <-chan struct{}
	mergeWindow                                       []<-chan struct{}
	deployFanOut                                      <-chan struct{}
	textVersionsEvents, textVersionsReleased          <-chan struct{}
}
