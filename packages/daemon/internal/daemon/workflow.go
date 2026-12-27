package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	legionclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type workflowRuntime struct {
<<<<<<< HEAD
	pool                                                    *store.Pool
	records                                                 record.Store
	architectStarts                                         sync.Map
	engine                                                  *workflow.Engine
	virtualWorkspaceOf                                      func(runtime.Locator) (bool, error)
	admission                                               *admit.Admission
	handlers                                                []intake.Handler
	dispatch                                                dispatch.Client
	taskIssues                                              *taskIssueQueue
	taskReady                                               chan struct{}
	completeReport                                          api.ReportCompleter
	runner                                                  *corerun.Runner[coredaemon.WorkflowState, coredaemon.WorkflowEvent, coredaemon.WorkflowEffect]
	startFailures                                           *startFailureQueue
	alerts                                                  *alertline.Route
	putProjectController                                    func(context.Context, string, dispatch.ProjectControllerPublication) (dispatch.ProjectControllerRecord, error)
	requestClose                                            func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error)
	controllerP0                                            bool
	recordStore                                             *record.Postgres
	stateRun                                                string
	bootSchemaVersion                                       int64
	issueLocks                                              *issuelock.Locks
	gatedSteps                                              []record.DesignStep
	bootRecord                                              int64
	bootStore                                               *store.Store
	release                                                 string
	tokens                                                  appauth.Tokens
	apps                                                    appauth.Source
	forget                                                  appauth.Forgetter
	grants                                                  *credential.Grants
	projectID                                               string
	dispatchProject                                         string
	stateDir                                                string
	log                                                     *slog.Logger
	acts                                                    paneActs
	conn                                                    atomic.Pointer[nats.Conn]
	dialed                                                  func(name string)
	consumers                                               *intake.Consumers
	setRankProjects                                         func(context.Context, []string) error
	outbox                                                  *outbox
	outboxWake                                              atomic.Pointer[outbox]
	overSupervisor                                          atomic.Pointer[supervisor]
	gatewayClassLane                                        atomic.Pointer[outbox]
	stopGatewayClassLane                                    func()
	stopLaunchMarks                                         func()
	catchUps                                                *catchUpPacing
	totalsClock                                             supervise.Clock
	totalsRead                                              func(agents []claim.Token, reads workflow.FactReads)
	finalsWaitBegan                                         func(agents []claim.Token)
	taskConfirmedApplied                                    func(token claim.Token, delivery string, err error)
	pauses                                                  *projectPause
	limits                                                  supervise.Limits
	dropConsumedEvent                                       func(intake.Fact) bool
	bootID                                                  string
	caughtUp                                                map[string]struct{}
	checkStatesRead                                         map[string]*checkStatesProgress
	listedSeqs                                              map[string]int64
	catchUpRootTimeout                                      time.Duration
	catchUpRetryDelay                                       time.Duration
	holdPollInterval                                        time.Duration
	controllerWake                                          time.Duration
	controllerFirstWake                                     time.Duration
	controllerTicks                                         <-chan time.Time
	workerTicks                                             <-chan time.Time
	owedWorkerEvents                                        func(context.Context)
	idleStore                                               *store.Store
	idleRuntime                                             issuePods
	idleTick                                                time.Duration
	releaseMark                                             *projectRelease
	releaseStopped                                          *releaseStoppedClaims
	now                                                     func() time.Time
	entrySweep                                              time.Duration
	entrySweepTicks                                         <-chan time.Time
	lingerWake                                              *lingerWake
	rankWake                                                chan struct{}
	rankClock                                               legionclock.Clock
	owedPasses                                              *owedPassTimer
	owedRest                                                time.Duration
	outboxSweep                                             time.Duration
	holdWarnAfter, holdWarnEvery                            time.Duration
	reconnectPollInterval, reconnectWarnEvery               time.Duration
	githubAPI                                               string
	defaultBranches                                         *defaultBranches
	roleFiles                                               *repositoryRoles
	repositories                                            *repositories
	installs                                                appauth.Installations
	followMu                                                sync.Mutex
	flowReasonVersion                                       atomic.Uint64
	followRequested                                         atomic.Uint64
	followApplied                                           atomic.Uint64
	followEvery                                             bool
	followOwed                                              map[string]bool
	followReadingEvery                                      bool
	followReading                                           map[string]bool
	recoveringMu                                            sync.Mutex
	recovering                                              map[string]bool
	silenced                                                map[string]map[string]bool
	releaseWaits                                            map[string]map[string]releaseWait
	recoveryHeldSince                                       time.Time
	recoveryBoundChecked                                    bool
	recheckAfter                                            func(time.Duration) <-chan time.Time
	refreshClock                                            legionclock.Clock
	listedWritesMu                                          sync.Mutex
	listedWritesOwed                                        map[string]listedWriteOwed
	issueReconcileWake                                      chan struct{}
	issueReconcileMu                                        sync.Mutex
	issueReconcileOwed                                      issueReconcileOwed
	issueReconcileReading                                   issueReconcileOwed
	issueRepairs                                            atomic.Uint64
	rereadWake, recoverWake, heldWake, liveWake, followWake chan struct{}
	heldMu                                                  sync.Mutex
	heldReads                                               map[string]limitedRead
	backfillPending                                         atomic.Bool
	unread                                                  map[string]string
	unreadMarks                                             map[string]uint64
	unreadMarked                                            uint64
	cacheReposMu                                            sync.Mutex
	cacheRepos                                              atomic.Pointer[[]ghrepo.Repository]
	launchedMu                                              sync.Mutex
	launched                                                map[string]ghbranch.Repository
	workspaceHeld                                           func(issue string, repo ghrepo.Repository) bool
	reviewAppLogin                                          string
	oneApp                                                  bool
	failed                                                  chan error
	life                                                    context.Context
	endLife                                                 context.CancelFunc
	leftFacts                                               unappliedFacts
	readied                                                 *wakeSet[claim.Token]
	etags                                                   *githubrest.ETags
	appCalls                                                *appCallBounds
	readBounds                                              *repositoryReadBounds
	rates                                                   *rateReader
	rateEvents                                              *rateEvents
	receipts                                                *githubrate.ReceiptStream
	ownsTransport                                           bool
||||||| merged common ancestors
	pool                                                               *store.Pool
	records                                                            record.Store
	engine                                                             *workflow.Engine
	virtualWorkspaceOf                                                 func(runtime.Locator) (bool, error)
	admission                                                          *admit.Admission
	handlers                                                           []intake.Handler
	dispatch                                                           dispatch.Client
	completeReport                                                     api.ReportCompleter
	runner                                                             *corerun.Runner[coredaemon.WorkflowState, coredaemon.WorkflowEvent, coredaemon.WorkflowEffect]
	startFailures                                                      *startFailureQueue
	alerts                                                             *alertline.Route
	putProjectController                                               func(context.Context, string, dispatch.ProjectControllerPublication) (dispatch.ProjectControllerRecord, error)
	requestClose                                                       func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error)
	controllerP0                                                       bool
	blockerEvidence                                                    func(context.Context, string) (dispatch.BlockerEvidence, error)
	recordStore                                                        *record.Postgres
	stateRun                                                           string
	bootSchemaVersion                                                  int64
	issueLocks                                                         *issuelock.Locks
	gatedSteps                                                         []record.DesignStep
	bootRecord                                                         int64
	bootStore                                                          *store.Store
	release                                                            string
	tokens                                                             appauth.Tokens
	apps                                                               appauth.Source
	forget                                                             appauth.Forgetter
	grants                                                             *credential.Grants
	projectID                                                          string
	dispatchProject                                                    string
	stateDir                                                           string
	log                                                                *slog.Logger
	acts                                                               paneActs
	conn                                                               atomic.Pointer[nats.Conn]
	dialed                                                             func(name string)
	consumers                                                          *intake.Consumers
	setRepositories                                                    func(ctx context.Context, repositories []ghrepo.Repository) error
	setRankProjects                                                    func(context.Context, []string) error
	githubBacklog                                                      githubBacklog
	catchUpBound, catchUpEvery                                         time.Duration
	outbox                                                             *outbox
	outboxWake                                                         atomic.Pointer[outbox]
	gatewayClassLane                                                   atomic.Pointer[outbox]
	stopGatewayClassLane                                               func()
	stopLaunchMarks                                                    func()
	catchUps                                                           *catchUpPacing
	totalsClock                                                        supervise.Clock
	totalsRead                                                         func(agents []claim.Token, reads workflow.FactReads)
	finalsWaitBegan                                                    func(agents []claim.Token)
	taskConfirmedApplied                                               func(token claim.Token, delivery string, err error)
	pauses                                                             *projectPause
	limits                                                             supervise.Limits
	dropConsumedEvent                                                  func(intake.Fact) bool
	bootID                                                             string
	caughtUp                                                           map[string]struct{}
	checkStatesRead                                                    map[string]*checkStatesProgress
	listedSeqs                                                         map[string]int64
	catchUpRootTimeout                                                 time.Duration
	catchUpRetryDelay                                                  time.Duration
	holdPollInterval                                                   time.Duration
	controllerWake                                                     time.Duration
	controllerFirstWake                                                time.Duration
	controllerTicks                                                    <-chan time.Time
	workerTicks                                                        <-chan time.Time
	owedWorkerEvents                                                   func(context.Context)
	keptSweepTicks                                                     <-chan time.Time
	idlePeriod                                                         time.Duration
	idleStore                                                          *store.Store
	idleRuntime                                                        issuePods
	idleTick                                                           time.Duration
	idleRepositoryDrifted                                              func(ctx context.Context, issue string) bool
	releaseMark                                                        *projectRelease
	releaseStopped                                                     *releaseStoppedClaims
	now                                                                func() time.Time
	entrySweep                                                         time.Duration
	entrySweepTicks                                                    <-chan time.Time
	lingerWake                                                         *lingerWake
	rankWake                                                           chan struct{}
	rankClock                                                          legionclock.Clock
	owedPasses                                                         *owedPassTimer
	owedRest                                                           time.Duration
	outboxSweep                                                        time.Duration
	holdWarnAfter, holdWarnEvery                                       time.Duration
	reconnectPollInterval, reconnectWarnEvery                          time.Duration
	githubAPI                                                          string
	defaultBranches                                                    *defaultBranches
	roleFiles                                                          *repositoryRoles
	repositories                                                       *repositories
	installs                                                           appauth.Installations
	followMu                                                           sync.Mutex
	flowReasonVersion                                                  atomic.Uint64
	followRequested                                                    atomic.Uint64
	followApplied                                                      atomic.Uint64
	followEvery                                                        bool
	followOwed                                                         map[string]bool
	followReadingEvery                                                 bool
	followReading                                                      map[string]bool
	recoveringMu                                                       sync.Mutex
	recovering                                                         map[string]bool
	silenced                                                           map[string]map[string]bool
	releaseWaits                                                       map[string]map[string]releaseWait
	recoveryHeldSince                                                  time.Time
	recoveryBoundChecked                                               bool
	recheckAfter                                                       func(time.Duration) <-chan time.Time
	refreshClock                                                       legionclock.Clock
	listedWritesMu                                                     sync.Mutex
	listedWritesOwed                                                   map[string]listedWriteOwed
	issueReconcileWake                                                 chan struct{}
	issueReconcileMu                                                   sync.Mutex
	issueReconcileOwed                                                 issueReconcileOwed
	issueReconcileReading                                              issueReconcileOwed
	issueRepairs                                                       atomic.Uint64
	rereadWake, recoverWake, heardWake, heldWake, liveWake, followWake chan struct{}
	heldMu                                                             sync.Mutex
	heldReads                                                          map[string]limitedRead
	backfillPending                                                    atomic.Bool
	heardMu                                                            sync.Mutex
	heard                                                              atomic.Pointer[[]ghrepo.Repository]
	heardPending                                                       atomic.Bool
	heardMissed                                                        []ghrepo.Repository
	unread                                                             map[string]string
	unreadMarks                                                        map[string]uint64
	unreadMarked                                                       uint64
	cacheReposMu                                                       sync.Mutex
	cacheRepos                                                         atomic.Pointer[[]ghrepo.Repository]
	launchedMu                                                         sync.Mutex
	launched                                                           map[string]ghbranch.Repository
	workspaceHeld                                                      func(issue string, repo ghrepo.Repository) bool
	reviewAppLogin                                                     string
	oneApp                                                             bool
	permissionsMu                                                      sync.Mutex
	permissions                                                        map[permissionKey]time.Time
	permissionTTL                                                      time.Duration
	limitedUntil                                                       time.Time
	failed                                                             chan error
	life                                                               context.Context
	endLife                                                            context.CancelFunc
	leftFacts                                                          unappliedFacts
	readied                                                            *wakeSet[claim.Token]
	handedOff                                                          *wakeSet[taskRead]
	mergeStates                                                        *wakeSet[pullRead]
	mergeStateMu                                                       sync.Mutex
	mergeStateQueued                                                   map[pullRead]*record.PullRequest
	mergeStateRunning                                                  map[pullRead]*mergeStateRun
	headRechecks                                                       map[pullRead]*headRecheck
	mergeStateRetry                                                    time.Duration
	mergeStateClock                                                    legionclock.Clock
	baseWake                                                           *wakeSet[string]
	baseReads                                                          map[string]*baseRead
	baseReadOf                                                         map[pullRead]string
	baseAsks                                                           uint64
	baseChunk                                                          int
	gateMu                                                             sync.Mutex
	gates                                                              map[string]*queryGate
	graphQLShare                                                       float64
	etags                                                              *githubrest.ETags
	appCalls                                                           *appCallBounds
	readBounds                                                         *repositoryReadBounds
	rates                                                              *rateReader
	rateEvents                                                         *rateEvents
	receipts                                                           *githubrate.ReceiptStream
	ownsTransport                                                      bool

	watchedRunClock interface {
		Sleep(context.Context, time.Duration) error
	}
=======
	pool                                                               *store.Pool
	records                                                            record.Store
	engine                                                             *workflow.Engine
	virtualWorkspaceOf                                                 func(runtime.Locator) (bool, error)
	admission                                                          *admit.Admission
	handlers                                                           []intake.Handler
	dispatch                                                           dispatch.Client
	runner                                                             *corerun.Runner[coredaemon.WorkflowState, coredaemon.WorkflowEvent, coredaemon.WorkflowEffect]
	startFailures                                                      *startFailureQueue
	alerts                                                             *alertline.Route
	putProjectController                                               func(context.Context, string, dispatch.ProjectControllerPublication) (dispatch.ProjectControllerRecord, error)
	requestClose                                                       func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error)
	closeState                                                         func(context.Context, string) (dispatch.CloseState, error)
	controllerP0                                                       bool
	blockerEvidence                                                    func(context.Context, string) (dispatch.BlockerEvidence, error)
	recordStore                                                        *record.Postgres
	stateRun                                                           string
	bootSchemaVersion                                                  int64
	issueLocks                                                         *issuelock.Locks
	gatedSteps                                                         []record.DesignStep
	bootRecord                                                         int64
	bootStore                                                          *store.Store
	release                                                            string
	tokens                                                             appauth.Tokens
	apps                                                               appauth.Source
	forget                                                             appauth.Forgetter
	grants                                                             *credential.Grants
	projectID                                                          string
	dispatchProject                                                    string
	stateDir                                                           string
	log                                                                *slog.Logger
	acts                                                               paneActs
	conn                                                               atomic.Pointer[nats.Conn]
	dialed                                                             func(name string)
	consumers                                                          *intake.Consumers
	setRepositories                                                    func(ctx context.Context, repositories []ghrepo.Repository) error
	setRankProjects                                                    func(context.Context, []string) error
	githubBacklog                                                      githubBacklog
	catchUpBound, catchUpEvery                                         time.Duration
	outbox                                                             *outbox
	outboxWake                                                         atomic.Pointer[outbox]
	gatewayClassLane                                                   atomic.Pointer[outbox]
	stopGatewayClassLane                                               func()
	stopLaunchMarks                                                    func()
	catchUps                                                           *catchUpPacing
	totalsClock                                                        supervise.Clock
	totalsRead                                                         func(agents []claim.Token, reads workflow.FactReads)
	finalsWaitBegan                                                    func(agents []claim.Token)
	taskConfirmedApplied                                               func(token claim.Token, delivery string, err error)
	pauses                                                             *projectPause
	limits                                                             supervise.Limits
	dropConsumedEvent                                                  func(intake.Fact) bool
	bootID                                                             string
	caughtUp                                                           map[string]struct{}
	checkStatesRead                                                    map[string]*checkStatesProgress
	listedSeqs                                                         map[string]int64
	catchUpRootTimeout                                                 time.Duration
	catchUpRetryDelay                                                  time.Duration
	holdPollInterval                                                   time.Duration
	controllerWake                                                     time.Duration
	controllerFirstWake                                                time.Duration
	controllerTicks                                                    <-chan time.Time
	workerTicks                                                        <-chan time.Time
	owedWorkerEvents                                                   func(context.Context)
	keptSweepTicks                                                     <-chan time.Time
	idlePeriod                                                         time.Duration
	idleStore                                                          *store.Store
	idleRuntime                                                        issuePods
	idleTick                                                           time.Duration
	idleRepositoryDrifted                                              func(ctx context.Context, issue string) bool
	releaseMark                                                        *projectRelease
	releaseStopped                                                     *releaseStoppedClaims
	now                                                                func() time.Time
	entrySweep                                                         time.Duration
	entrySweepTicks                                                    <-chan time.Time
	lingerWake                                                         *lingerWake
	rankWake                                                           chan struct{}
	rankClock                                                          legionclock.Clock
	owedPasses                                                         *owedPassTimer
	owedRest                                                           time.Duration
	outboxSweep                                                        time.Duration
	holdWarnAfter, holdWarnEvery                                       time.Duration
	reconnectPollInterval, reconnectWarnEvery                          time.Duration
	githubAPI                                                          string
	defaultBranches                                                    *defaultBranches
	roleFiles                                                          *repositoryRoles
	repositories                                                       *repositories
	installs                                                           appauth.Installations
	followMu                                                           sync.Mutex
	flowReasonVersion                                                  atomic.Uint64
	followRequested                                                    atomic.Uint64
	followApplied                                                      atomic.Uint64
	followEvery                                                        bool
	followOwed                                                         map[string]bool
	followReadingEvery                                                 bool
	followReading                                                      map[string]bool
	recoveringMu                                                       sync.Mutex
	recovering                                                         map[string]bool
	silenced                                                           map[string]map[string]bool
	releaseWaits                                                       map[string]map[string]releaseWait
	recoveryHeldSince                                                  time.Time
	recoveryBoundChecked                                               bool
	recheckAfter                                                       func(time.Duration) <-chan time.Time
	refreshClock                                                       legionclock.Clock
	listedWritesMu                                                     sync.Mutex
	listedWritesOwed                                                   map[string]listedWriteOwed
	issueReconcileWake                                                 chan struct{}
	issueReconcileMu                                                   sync.Mutex
	issueReconcileOwed                                                 issueReconcileOwed
	issueReconcileReading                                              issueReconcileOwed
	issueRepairs                                                       atomic.Uint64
	rereadWake, recoverWake, heardWake, heldWake, liveWake, followWake chan struct{}
	heldMu                                                             sync.Mutex
	heldReads                                                          map[string]limitedRead
	backfillPending                                                    atomic.Bool
	heardMu                                                            sync.Mutex
	heard                                                              atomic.Pointer[[]ghrepo.Repository]
	heardPending                                                       atomic.Bool
	heardMissed                                                        []ghrepo.Repository
	unread                                                             map[string]string
	unreadMarks                                                        map[string]uint64
	unreadMarked                                                       uint64
	cacheReposMu                                                       sync.Mutex
	cacheRepos                                                         atomic.Pointer[[]ghrepo.Repository]
	launchedMu                                                         sync.Mutex
	launched                                                           map[string]ghbranch.Repository
	workspaceHeld                                                      func(issue string, repo ghrepo.Repository) bool
	reviewAppLogin                                                     string
	oneApp                                                             bool
	permissionsMu                                                      sync.Mutex
	permissions                                                        map[permissionKey]time.Time
	permissionTTL                                                      time.Duration
	limitedUntil                                                       time.Time
	failed                                                             chan error
	life                                                               context.Context
	endLife                                                            context.CancelFunc
	leftFacts                                                          unappliedFacts
	readied                                                            *wakeSet[claim.Token]
	handedOff                                                          *wakeSet[taskRead]
	mergeStates                                                        *wakeSet[pullRead]
	mergeStateMu                                                       sync.Mutex
	mergeStateQueued                                                   map[pullRead]*record.PullRequest
	mergeStateRunning                                                  map[pullRead]*mergeStateRun
	headRechecks                                                       map[pullRead]*headRecheck
	mergeStateRetry                                                    time.Duration
	mergeStateClock                                                    legionclock.Clock
	baseWake                                                           *wakeSet[string]
	baseReads                                                          map[string]*baseRead
	baseReadOf                                                         map[pullRead]string
	baseAsks                                                           uint64
	baseChunk                                                          int
	gateMu                                                             sync.Mutex
	gates                                                              map[string]*queryGate
	graphQLShare                                                       float64
	etags                                                              *githubrest.ETags
	appCalls                                                           *appCallBounds
	readBounds                                                         *repositoryReadBounds
	rates                                                              *rateReader
	rateEvents                                                         *rateEvents
	receipts                                                           *githubrate.ReceiptStream
	ownsTransport                                                      bool

	watchedRunClock interface {
		Sleep(context.Context, time.Duration) error
	}
>>>>>>> d4c493a1
}

func openWorkflow(ctx context.Context, cfg config.Config, st *store.Store, run string, projectID string, dispatchTransport http.RoundTripper, hookPrompts map[string]string, repos *repositories, installed *appauth.Installed, log *slog.Logger, suppliedTokens appauth.Source, githubAPI string, pacer *wakepace.Pacer, release string, clock func() time.Time, source func(uint64) (uint64, error), appCalls *appCallBounds, acts paneActs, quota *gitHubQuotaListener) (opened *workflowRuntime, _ error) {
	if cfg.DispatchURL == "" {
		return nil, nil
	}
	ctx = pg.Track(ctx, pg.ClassBoot)
	log.Info("legion workflow boot stage", "stage", "config")
	tokens := suppliedTokens
	var owned *appauth.Manager
	var rates *rateReader
	var events *rateEvents
	var receipts *githubrate.ReceiptStream
	if tokens == nil {
		var counter *githubrate.Counter
		owned, counter = countingTokens(cfg.GitHubApps, githubAPI, recordRateReleases(st.Pool(), log), log)
		if quota != nil {
			quota.observe(counter)
		}
		receipts = githubrate.NewReceiptStream(githubrate.NativeIdentity("daemon", cfg.Revision), log, time.Now)
		counter.SetReceiptStream(receipts)
		tokens = owned
		rates = newRateReader(owned, counter, cfg.GitHubApps, cfg.Project, githubAPI, log)
		events = newRateEvents(counter, st.Pool(), cfg.GitHubApps, cfg.Project, rates.listedScopes, log)
	}
	ownsTransport := owned != nil
	defer func() {
		if opened != nil {
			return
		}
		if owned != nil {
			owned.Close()
		}
		if ownsTransport {
			githubrest.SetTransport(nil)
			receipts.Close()
		}
	}()
	installs, ok := tokens.(appauth.Installations)
	if !ok {
		return nil, fmt.Errorf("the GitHub App token source answers no App installation on a repository, which the daemon reads both role Apps' installations on each repository it works with")
	}
	logins, ok := tokens.(appauth.Logins)
	if !ok {
		return nil, fmt.Errorf("the GitHub App token source answers no App login, which the workflow judges pushes and reviews by")
	}
	forget, ok := tokens.(appauth.Forgetter)
	if !ok {
		return nil, fmt.Errorf("the GitHub App token source cannot drop a token GitHub refused, which a review's reads mint again")
	}
	client := daemonDispatchClient(cfg, dispatchTransport, release, log)
	w := &workflowRuntime{
		tokens: tokens, apps: tokens, forget: forget, installs: installs, dispatch: client, requestClose: client.RequestClose, closeState: client.ReadCloseState, repositories: repos,
		grants: credential.New(nil), projectID: projectID, dispatchProject: cfg.Project, stateDir: cfg.StateDir, acts: acts, log: log, release: release,
		failed:     make(chan error, 1),
		rereadWake: make(chan struct{}, 1), recoverWake: make(chan struct{}, 1),
		heldWake: make(chan struct{}, 1), liveWake: make(chan struct{}, 1), followWake: make(chan struct{}, 1), issueReconcileWake: make(chan struct{}, 1),
		readied: newWakeSet[claim.Token](), etags: githubrest.NewETags(etagBytes),
		controllerWake: cfg.ControllerWakeInterval, githubAPI: githubAPI, now: clock, appCalls: appCalls,
		defaultBranches: newDefaultBranches(tokens, repos, githubAPI, defaultBranchTTL, time.Now),
		rates:           rates, rateEvents: events, receipts: receipts, ownsTransport: ownsTransport,
	}
	w.life, w.endLife = context.WithCancel(context.Background())
	w.defaultBranches.onHold = w.heldThroughLimit
	w.roleFiles = newRepositoryRoles(tokens, repos, githubAPI, w.defaultBranches, cfg.Project, client.ProjectDefaultRepo, clock, log)
	alerts, err := alertRouteFromEnvironment(ctx, log, cfg.Project)
	if err != nil {
		return nil, err
	}
	w.alerts = alerts
	log.Info("legion workflow boot stage", "stage", "appauth")
	waits := newStartWaits(w.callBounds())
	reviewAppLogin, err := appLoginsAtBoot(ctx, logins, cfg.GitHubApps.OneAppForBothRoles, waits, log)
	if err != nil {
		return nil, err
	}
	w.oneApp = cfg.GitHubApps.OneAppForBothRoles
	implementCredential := "private_key_command"
	if cfg.GitHubApps.Implement.TokenCommand != "" {
		implementCredential = "token_command"
	}
	log.Info("legion daemon: github apps", "project", cfg.Project, "one_app_for_both_roles", w.oneApp,
		"implement_app_id", strings.TrimSpace(cfg.GitHubApps.Implement.AppID), "review_app_id", strings.TrimSpace(cfg.GitHubApps.Review.AppID),
		"review_login", reviewAppLogin, "implement_credential", implementCredential)
	readOwners := tokens.InstalledOwners
	if owned != nil {
		readOwners = owned.BootInstalledOwners
	}
	if err := proveAppKeys(ctx, readOwners, installed, w.oneApp, waits, log); err != nil {
		return nil, err
	}
	w.catchUps = &catchUpPacing{ctx: ctx, pool: st.Pool(), pacer: pacer, now: clock, wake: w.wakeOutbox, log: log}
	w.recordStore = record.NewStore()
	w.records = projectRecords{Store: w.recordStore, project: cfg.Project, wake: w.wakeOutbox, live: w.wakeLive, overMoved: w.overMoved,
		log: log, catchUps: w.catchUps, gateSteps: cfg.Gates.Steps(), publishGates: true, starts: &w.architectStarts}
	w.pool = st.Pool()
	w.startFailures = newStartFailureQueue(func(ctx context.Context, token claim.Token, identity supervise.StartObligation, launch uint64, text string) (bool, error) {
		if identity.Project != w.dispatchProject {
			return false, fmt.Errorf("the start failure names project %s, not this daemon's project", identity.Project)
		}
		var written bool
		err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			written, err = w.records.RecordLiveStartFailure(ctx, tx, token, identity, launch, text)
			return err
		})
		return written, err
	}, time.Second)
	engineCfg := engineConfig(cfg, reviewAppLogin, hookPrompts)
	if engineCfg.Pods, err = st.PodRecordsOf(cfg.Project); err != nil {
		return nil, err
	}
	engineCfg.Repositories, engineCfg.NoteUnread = w, w.noteUnread
	engineCfg.HearRepository = w.hearRecorded
	engineCfg.FollowIssue = w.requestFollowOf
	engineCfg.StepAgent = w.stepAgent
	engineCfg.ReadTotals = w.readTotals
	engineCfg.FinalWriteStarted = w.finalWriteStarted
	if pacer != nil {
		engineCfg.HoldCatchUp = w.catchUps.hold
	}
	engineCfg.MessageMarked = w.messageMarked
	engineCfg.BootRelaunches = w.bootRelaunches
	engineCfg.PublishRoleHolders = w.enqueueRoleHolders
	engineCfg.Clock = clock
	engineCfg.ExperimentSource = source
	w.issueLocks = &issuelock.Locks{}
	engineCfg.IssueLocks = w.issueLocks
	var handlers []intake.Handler
	w.engine, w.admission, handlers = composeWorkflow(w.records, cfg, engineCfg, w.workflowCore, clock, log)
	w.lingerWake = newLingerWake()
	w.admission.UseLingerWake(w.lingerWake.arm)
	w.owedPasses = newOwedPassTimer()
	w.admission.UseOwedPassTimer(w.owedPasses)
	w.useRankWake()
	w.handlers, w.reviewAppLogin = handlers, reviewAppLogin
	w.gatedSteps = cfg.Gates.Steps()
	if err := w.recordBoot(ctx, st, run, api.SettingsOf(cfg)); err != nil {
		return nil, err
	}
	if err := w.configureTaskWorkflow(cfg, client); err != nil {
		return nil, err
	}
	defer func() {
		if opened == nil {
			w.stampRecordedBoot()
		}
	}()
	left, err := backfillRepositories(ctx, repositoryBackfill{
		pool: w.pool, records: w.records, client: w.dispatch, project: cfg.Project, stateDir: cfg.StateDir,
		acts: w.acts, named: w.defaultBranches, renames: cfg.RepositoryRenames, reads: w.reads(), log: log,
	})
	if err != nil {
		return nil, err
	}
	w.backfillPending.Store(left)
	if err := w.queueGatedStepsPublish(ctx); err != nil {
		return nil, err
	}
	if err := w.queueRecordedGatesPublish(ctx); err != nil {
		return nil, err
	}
	if err := w.queueRoleHoldersPublish(ctx); err != nil {
		return nil, err
	}
	if cfg.DispatchTokenBroker {
		w.putProjectController, w.controllerP0 = client.PutProjectController, cfg.ControllerP0
		st.PublishProjectController(projectID, w.enqueueProjectController)
		if err := st.AdvanceControllerPublication(ctx, projectID); err != nil {
			return nil, fmt.Errorf("queue the controller publication at boot: %w", err)
		}
	}
	return w, nil
}

var errTotalsBound = errors.New("the read of an agent's calls ran out its bound")

func (w *workflowRuntime) phaseRole(ctx context.Context, key string) (claim.Role, error) {
	issue, err := w.recordedIssue(ctx, key)
	if err != nil {
		return "", fmt.Errorf("read %s for the role of its phase: %w", key, err)
	}
	if issue == nil {
		return "", nil
	}
	if open, ok := issue.FirstOpenStep(); ok {
		return open.Role, nil
	}
	return "", nil
}

func (w *workflowRuntime) waitsOnChildren(ctx context.Context, c supervise.Claim) (bool, error) {
	waits := false
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil || !issue.WaitsOnChildren() {
			return err
		}
		if len(issue.Running) == 0 {
			waits = true
			return nil
		}
		runs, err := w.records.Runs(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		waits = !slices.ContainsFunc(issue.Running, func(step record.RunningStep) bool {
			return workflow.WorksItsRolesStep(c, *issue, step, runs)
		})
		return nil
	}); err != nil {
		return false, fmt.Errorf("read %s for its wait on its open children: %w", c.Issue, err)
	}
	return waits, nil
}

func (w *workflowRuntime) reconcile(ctx context.Context) error {
	w.relistCovered()
	issues, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
	if err != nil {
		return fmt.Errorf("list Dispatch issues for admission: %w", err)
	}
	w.listedSeqs = make(map[string]int64, len(issues))
	for _, summary := range issues {
		if summary.LastSeq > 0 {
			w.listedSeqs[summary.Key] = summary.LastSeq
		}
	}
	refused, leftOut, err := w.reconcileListing(ctx, issues, nil, true, nil)
	if err != nil {
		return err
	}
	w.oweListedWrites(leftOut)
	if len(refused) != 0 {
		w.log.Info("workflow: the boot's listing was older than an issue fact the daemon had applied for these issues, so it recorded nothing of them; each waits for its next event or the next boot",
			"issues", refused)
	}
	return nil
}

func (w *workflowRuntime) reconcileListing(ctx context.Context, issues []dispatch.IssueSummary, keep func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool, boot bool, watch *listingWatch) ([]string, map[string]listedWriteOwed, error) {
	held, err := w.catchUpListedOwnWrites(ctx, issues)
	if err != nil {
		return nil, nil, err
	}
	var records map[string]*record.Issue
	var walk ancestry
	if keep != nil || len(issues) > 0 {
		if records, walk, err = w.listingAncestry(ctx, issues); err != nil {
			return nil, nil, err
		}
	}
	scope := make([]dispatch.IssueSummary, 0, len(issues))
	for _, summary := range issues {
		if keep == nil || keep(records, summary) {
			scope = append(scope, summary)
		}
	}
	listed := make([]intake.DispatchIssue, 0, len(scope))
	leftOut := map[string]listedWriteOwed{}
	reconcile := watch != nil
	for _, summary := range scope {
		fact := intake.ListedIssue(summary)
		if watch != nil {
			if read, ok := watch.reads[summary.Key]; ok && read.Seq == fact.Seq {
				fact.Links, fact.LinksKnown = read.Links, read.LinksKnown
			}
		}
		labelledTriageRoot := fact.LabelledTriageRoot()
		switch {
		case records[summary.Key] != nil || fact.Status == "todo":
			prepared, err := w.prepareListed(ctx, records, walk, fact, boot)
			if err != nil {
				return nil, nil, fmt.Errorf("prepare the repository of %s for admission: %w", summary.Key, err)
			}
			fact.Ancestry, fact.RepositoryRead = prepared.Ancestry, prepared.RepositoryRead
			fact.RepositoryRefusal, fact.RepositoryRefusalKind = prepared.RepositoryRefusal, prepared.RepositoryRefusalKind
			fact.PreparedAgainst = prepared.PreparedAgainst
			if recorded := records[summary.Key]; recorded != nil {
				change, err := w.listedWrite(ctx, *recorded, fact)
				if w.listedWriteLeftOut(summary.Key, err, reconcile, reconcile && !issueStale(*recorded, summary)) {
					leftOut[summary.Key] = listedWriteOwed{seq: summary.LastSeq, inWorkflow: record.InWorkflow(*recorded)}
					continue
				}
				if err != nil {
					return nil, nil, fmt.Errorf("prepare the write of the status the listing shows of %s for admission: %w", summary.Key, err)
				}
				if change != nil {
					fact.DaemonActor = change.DaemonActor
					if change.Actor.Person() {
						fact.StatusMoveSeq, fact.PersonActor = change.Seq, change.Person()
					}
					if change.Actor.Kind == "session" && !change.DaemonActor {
						fact.ActorSession = change.Actor.ID
					}
				}
			}
		case labelledTriageRoot:
			fact.LabelSetter, err = w.labelSetter(ctx, summary.Key)
			if w.leftOutOfListing(summary.Key, err) {
				continue
			}
			if err != nil {
				return nil, nil, fmt.Errorf("prepare who set the label of %s for admission: %w", summary.Key, err)
			}
		}
		listed = append(listed, fact)
	}
	target, err := w.consumers.DispatchTarget(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read notification stream target: %w", err)
	}
	position, err := w.consumers.ReconcilePosition(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read Dispatch consumer position: %w", err)
	}
	var refused []string
	if err := store.TransactScoped(ctx, w.pool, "reconcile admission", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		refused = nil
		ctx, settle := intake.OpenSettlers(ctx, w.handlers...)
		if boot {
			removed, refilled, err := w.records.TakeDispatchRefill(ctx, tx, w.dispatchProject)
			if err != nil {
				return err
			}
			if refilled {
				inListing := make(map[string]bool, len(scope))
				for _, summary := range scope {
					inListing[summary.Key] = true
				}
				unlisted := make([]string, 0, len(removed))
				for _, key := range removed {
					if !inListing[key] {
						unlisted = append(unlisted, key)
					}
				}
				pg.OnCommit(ctx, func() {
					w.log.Info("workflow: the first boot on this release refilled the copy of Dispatch's issues from the listing",
						"project", w.dispatchProject, "removed", len(removed), "written", len(scope), "removedUnlisted", unlisted)
				})
			}
		}
		if err := blockers.Reconcile(ctx, tx, w.records, w.dispatchProject, scope); err != nil {
			return err
		}
		if boot {
			if err := w.holdForCatchUp(ctx, tx); err != nil {
				return err
			}
			if err := w.releaseParkedClaims(ctx, tx, scope); err != nil {
				return err
			}
		}
		reconcile := w.admission.Reconcile
		if !boot {
			reconcile = w.admission.Recover
		}
		decided, err := w.outsidePendingOwnWrites(ctx, tx, listed, held)
		if err != nil {
			return err
		}
		if watch != nil {
			if watch.before, err = w.recordsOfFacts(ctx, tx, decided); err != nil {
				return err
			}
		}
		if refused, err = reconcile(ctx, tx, decided, target, position); err != nil {
			return err
		}
		if err := settle(ctx, tx); err != nil {
			return err
		}
		if watch != nil {
			if watch.after, err = w.recordsOfFacts(ctx, tx, decided); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("reconcile admission: %w", err)
	}
	return refused, leftOut, nil
}

type listingWatch struct {
	before, after map[string]*record.Issue
	reads         map[string]intake.DispatchIssue
}

func (w *workflowRuntime) leftOutOfListing(key string, err error) bool {
	var unreadable *dispatch.EventLogError
	if !errors.As(err, &unreadable) {
		return false
	}
	w.log.Error("workflow: the listing leaves out of admission an issue whose Dispatch event log cannot be read",
		"issue", key, "event", unreadable.Event, "seq", unreadable.Seq, "error", err)
	return true
}

const etagBytes = 16 << 20
