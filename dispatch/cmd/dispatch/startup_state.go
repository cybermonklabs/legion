package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/accesslog"
	"github.com/cybermonklabs/legion/dispatch/internal/acpview"
	"github.com/cybermonklabs/legion/dispatch/internal/agentstream"
	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/documents"
	"github.com/cybermonklabs/legion/dispatch/internal/api/search"
	"github.com/cybermonklabs/legion/dispatch/internal/api/search/searchkit"
	"github.com/cybermonklabs/legion/dispatch/internal/auth"
	"github.com/cybermonklabs/legion/dispatch/internal/config"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/embed"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/files"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/githubreads"
	"github.com/cybermonklabs/legion/dispatch/internal/identity"
	"github.com/cybermonklabs/legion/dispatch/internal/outbox"
	"github.com/cybermonklabs/legion/dispatch/internal/privateprojects"
	"github.com/cybermonklabs/legion/dispatch/internal/processes"
	"github.com/cybermonklabs/legion/dispatch/internal/readiness"
	"github.com/cybermonklabs/legion/dispatch/internal/redeliver"
	"github.com/cybermonklabs/legion/dispatch/internal/rolesend"
	"github.com/cybermonklabs/legion/dispatch/internal/routes"
	"github.com/cybermonklabs/legion/dispatch/internal/startup"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/peoplestore"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/oidc"
	"github.com/cybermonklabs/legion/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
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
