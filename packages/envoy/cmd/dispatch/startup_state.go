package main

import (
	"context"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legionfacts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/privateprojects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/readiness"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/redeliver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/startup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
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
	lines       eventline.StopWindow
	grace       time.Duration
	holds       testHolds
	ctx         context.Context
	cancel      context.CancelFunc
	cancelWork  context.CancelCauseFunc

	listener    net.Listener
	server      *http.Server
	serveErr    <-chan error
	gate        *readinessGate
	observer    *accesslog.Observer
	accessLines *accesslog.Lines
	log         *switchedLines
	diagnostics *accesslog.Lines
	stopReport  *accesslog.Lines

	runner          jobRunner
	leaseCallers    *store.LeaseCallers
	leases          bootLeases
	declaredCallers []string

	natsTries        bus.StartTries
	natsClient       *bus.Client
	replyPath        *bus.ReplyPath
	outboxLaneWindow int
	presence         *streamPresence
	agentStream      agentstream.Source
	agentPublisher   core.AgentPublisher
	natsAccess       natsAccesses
	roleSender       rolesend.Sender

	database                  *store.Store
	mergeWindow               []string
	approvalCheck             mergewindow.ApprovalCheck
	mergeableReadSince        time.Time
	attributor                *delivery.Attributor
	intakeLimits              delivery.IntakeLimits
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
	rooms                  *envoybus.Rooms
	specForm               core.SpecForm
	decisionStep           *docs.DecisionStep
	serviceTokens          *oidc.VerifierSet
	issuerHealth           issuers
	embedder               embed.Embedder
	keepWarm               *embed.AzureClient
	meaningVectorResidency *searchkit.MeaningVectorResidency
	gitHubCalls            *githubrate.Counter
	githubRatePublications *metrics.Counter
	built                  routes.AppContextOptions
	met                    *metrics.Registry
	shares                 *accesslog.Shares

	gitHubConditional *githubapp.ConditionalReads

	appCtx *routes.AppContext

	outboxPublisher *outbox.Outbox
	outboxStopped   <-chan struct{}

	listenerHub             *pglisten.Hub
	logWaker                *events.LogWaker
	wakes                   startupWakes
	privateProjectsCompared <-chan error
	privateProjects         *privateprojects.Writer
	registered              atomic.Pointer[processes.Registration]

	recordGitHubRead       githubreads.Recorder
	gitHubReadCopy         *githubreads.Copy
	sweeper                *redeliver.Sweeper
	ciReconcileInterval    time.Duration
	ciRecordClock          clock.Clock
	ciInstance             *registeredInstance
	ciPollingAvailable     bool
	ciPollingActive        atomic.Bool
	windowRecords          delivery.CIRecords
	windowReconcileRecords delivery.CIRecords
	reconcile              *delivery.Reconcile

	intakes            *intakeJoin
	waitFill           func()
	countStops         []stopStep
	waitPush           func()
	waitKeepWarm       func()
	waitCancel         func()
	waitMergeReads     func()
	waitMergeBot       func()
	upkeepStopped      <-chan struct{}
	testerWaitsStopped <-chan struct{}
	embeddingStopped   <-chan struct{}
	stopGitHubRate     func()
	exitAfterIntakes   func()
	announcer          *startup.Announcer
	background         api.Background
	routesHandler      http.Handler
	serving            chan struct{}
	exitDeadline       time.Time
	stopping           stopProgress
}

type startupWakes struct {
	upkeep                                            <-chan struct{}
	embeddings, settings, legionSettings, gitHubReads <-chan struct{}
	ciServing                                         <-chan struct{}
	gitHubAuthority                                   <-chan struct{}
	excerpts, editNotices, events, checkStates        <-chan struct{}
	blockIndexTest                                    blockIndexTestWake
	factsEvents, factsState, factsChanges             <-chan struct{}
	factsWorkflow                                     *legionfacts.WorkflowSignals
	schema                                            <-chan struct{}
	windowRefresh                                     <-chan struct{}
	mergeWindow                                       []<-chan struct{}
	mergeGroupCancel                                  <-chan struct{}
	deployFanOut                                      <-chan struct{}
	textVersionsEvents, textVersionsReleased          <-chan struct{}
	pushEvents, pushReleased                          <-chan struct{}
	searchItemsQueue, outboxEvents                    <-chan struct{}
	fileText                                          documents.FileTextWakes
	taskProgressOwed, taskProgressMembership          <-chan struct{}
	announcerMembership, announcerAnnounced           <-chan struct{}
	privateProjects, eventStore                       <-chan struct{}
	keptCounts                                        <-chan struct{}
}
