package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/acpview"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/redeliver"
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
	natsLog          *slog.Logger
	natsClient       *bus.Client
	replyPath        *bus.ReplyPath
	outboxLaneWindow int
	outboxRoundTrips *outbox.RoundTrips
	presence         *streamPresence
	agentStream      agentstream.Source
	agentRelay       acpview.Dial
	agentPublisher   core.AgentPublisher
	natsAccess       natsAccesses
	roleSender       rolesend.Sender

	database, requests        *store.Store
	mergeWindow               []string
	attributor                *delivery.Attributor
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
	stopCount              func()
	sendLastStamps         func(by time.Time)
	documentService        *docs.Service
	rooms                  *envoybus.Rooms
	specForm               core.SpecForm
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
	// appHolds holds the App calls of this process's clients for an App limit the listener's
	// webhook redelivery sweep met and has not yet forwarded into the GitHub rate limits, which its
	// watch of the sweep's hold carries there (newListenerAppHolds).
	appHolds githubapp.AppHolds
	// appHoldReport reports each App limit the listener's sweep forwards or owes, once recorded, in
	// the App's github_rate message (githubapp.AppLimitReport).
	appHoldReport func(limitstate.Limit)
	// appSightings keeps when a carry in this process first read each App limit the sweep's hold
	// owes, which the watch of the hold (appHolds) and the server's carry (holdCarry) share, so
	// either measures a limit's age from the first read of it in the process
	// (redeliver.Sightings).
	appSightings *redeliver.Sightings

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
	redeliveryGate     <-chan struct{}
}

type startupWakes struct {
	upkeep                                            <-chan struct{}
	embeddings, settings, legionSettings, gitHubReads <-chan struct{}
	ciServing                                         <-chan struct{}
	gitHubAuthority                                   <-chan struct{}
	excerpts, editNotices, events, checkStates        <-chan struct{}
	leftBlockIndexes                                  *docs.LeftBlockIndexes
	blockIndexTest                                    blockIndexTestWake
	schema                                            <-chan struct{}
	windowRefresh                                     <-chan struct{}
	mergeWindow                                       []<-chan struct{}
	mergeGroupCancel                                  <-chan struct{}
	deployFanOut                                      <-chan struct{}
	textVersionsEvents, textVersionsReleased          <-chan struct{}
	pushEvents, pushReleased                          <-chan struct{}
	searchItemsQueue, outboxEvents                    <-chan struct{}
	fileText                                          documents.FileTextWakes
	versionWords                                      [search.VersionWordsBuilders]<-chan struct{}
	taskProgressOwed, taskProgressMembership          <-chan struct{}
	announcerMembership, announcerAnnounced           <-chan struct{}
	privateProjects, eventStore                       <-chan struct{}
	keptCounts                                        <-chan struct{}
}
