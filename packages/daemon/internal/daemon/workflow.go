package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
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
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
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
	pool                                                    *store.Pool
	records                                                 record.Store
	architectStarts                                         sync.Map
	admissionWaits                                          sync.Map
	stopReleases                                            sync.Map
	lostRetros                                              sync.Map
	waitingRetros                                           sync.Map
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
	putProjectController                                    func(context.Context, string, dispatch.ProjectControllerPublication) (legion.ProjectControllerRecord, error)
	requestClose                                            func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error)
	closeState                                              func(context.Context, string) (dispatch.CloseState, error)
	controllerP0                                            bool
	recordStore                                             *record.Postgres
	stateRun                                                string
	selectedClaims                                          *selectedClaimPublication
	bootSchemaVersion                                       int64
	issueLocks                                              *issuelock.Locks
	gatedSteps                                              []record.DesignStep
	bootRecord                                              int64
	bootStore                                               *store.Store
	tokens                                                  appauth.Tokens
	apps                                                    appauth.Source
	forget                                                  appauth.Forgetter
	grants                                                  *credential.Grants
	projectID                                               string
	dispatchProject                                         string
	agentRuns                                               *taskwayRuns
	agentProgramOf                                          func(claim.Role) string
	custodyRefusals                                         taskCustodyRefusals
	taskEnds                                                *taskEnds
	unprovedEnds                                            sync.Map
	taskEndsRead                                            sync.Map
	formerWaits                                             sync.Map
	podRounds                                               sync.Map
	stateDir                                                string
	log                                                     *slog.Logger
	acts                                                    paneActs
	conn                                                    atomic.Pointer[nats.Conn]
	consumers                                               *intake.Consumers
	setRankProjects                                         func(context.Context, []string) error
	outbox                                                  *outbox
	outboxWake                                              atomic.Pointer[outbox]
	overSupervisor                                          atomic.Pointer[supervisor]
	gatewayClassLane                                        atomic.Pointer[outbox]
	taskNotices                                             atomic.Pointer[taskwayNotices]
	stopGatewayClassLane                                    func()
	stopLaunchMarks                                         func()
	catchUps                                                *catchUpPacing
	totalsClock                                             supervise.Clock
	totalsRead                                              func(agents []claim.Token, reads workflow.FactReads)
	modelTotalsDiscovering                                  sync.Map
	modelTotalsStreams                                      sync.Map
	modelTotalsJoined                                       func(claim.Token)
	finalsWaitBegan                                         func(agents []claim.Token)
	taskConfirmedApplied                                    func(token claim.Token, delivery string, err error)
	beforeAdmissionMove                                     func(ctx context.Context, issue, operation string) error
	pauses                                                  *projectPause
	limits                                                  supervise.Limits
	dropConsumedEvent                                       func(intake.Fact) bool
	bootID                                                  string
	caughtUp                                                map[string]struct{}
	catchUpRootTimeout                                      time.Duration
	catchUpRetryDelay                                       time.Duration
	holdPollInterval                                        time.Duration
	controllerWake                                          time.Duration
	controllerFirstWake                                     time.Duration
	controllerTicks                                         <-chan time.Time
	logCapabilities                                         func()
	workerTicks                                             <-chan time.Time
	owedWorkerEvents                                        func(context.Context)
	idleStore                                               *store.Store
	idleRuntime                                             issuePods
	idleTick                                                time.Duration
	releaseMark                                             *projectRelease
	releaseStopped                                          *releaseStoppedClaims
	closedTaskReleases                                      closedTaskReleases
	now                                                     func() time.Time
	lingerWake                                              *lingerWake
	rankWake                                                chan struct{}
	rankClock                                               legionclock.Clock
	owedPasses                                              *owedPassTimer
	retainedRelist                                          *retainedRelist
	owedRest                                                time.Duration
	orderReadLimit                                          time.Duration
	outboxSweep                                             time.Duration
	holdWarnAfter, holdWarnEvery                            time.Duration
	reconnectPollInterval, reconnectWarnEvery               time.Duration
	githubAPI                                               string
	defaultBranches                                         *defaultBranches
	roleFiles                                               *repositoryRoles
	cacheNotes                                              atomic.Pointer[runtime.RepositoryCacheNotifier]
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
	followFresh                                             freshWork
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
	recoveryReclaimMu                                       sync.Mutex
	recoveryReclaimOwed                                     bool
	issueReconcileWake                                      chan struct{}
	issueReconcileMu                                        sync.Mutex
	issueReconcileOwed                                      issueReconcileOwed
	issueReconcileReading                                   issueReconcileOwed
	issueReconcileFresh                                     freshWork
	issueRepairs                                            atomic.Uint64
	linkDebtWake                                            chan struct{}
	linkDebtFailed                                          map[string]int64
	linkDebtAfter                                           string
	linkDebtYielded                                         bool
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
}

func openWorkflow(ctx context.Context, cfg config.Config, st *store.Store, run string, projectID string, dispatchTransport http.RoundTripper, hookPrompts map[string]string, repos *repositories, installed *appauth.Installed, log *slog.Logger, suppliedTokens appauth.Source, githubAPI string, pacer *wakepace.Pacer, release string, clock func() time.Time, source func(uint64) (uint64, error), appCalls *appCallBounds, acts paneActs, quota *gitHubQuotaListener, beginStop func()) (opened *workflowRuntime, _ error) {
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
	var w *workflowRuntime
	defer func() {
		if opened != nil {
			return
		}
		beginStop()
		if w != nil {
			w.stampRecordedBoot()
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
	client := daemonDispatchClient(cfg, dispatchTransport, release)
	w = &workflowRuntime{
		tokens: tokens, apps: tokens, forget: forget, installs: installs, dispatch: client, requestClose: client.RequestClose, closeState: client.ReadCloseState, repositories: repos,
		grants: credential.New(nil), projectID: projectID, dispatchProject: cfg.Project, stateDir: cfg.StateDir, acts: acts, log: log,
		failed:     make(chan error, 1),
		rereadWake: make(chan struct{}, 1), recoverWake: make(chan struct{}, 1),
		heldWake: make(chan struct{}, 1), liveWake: make(chan struct{}, 1), followWake: make(chan struct{}, 1), issueReconcileWake: make(chan struct{}, 1),
		linkDebtWake: make(chan struct{}, 1),
		readied:      newWakeSet[claim.Token](), etags: githubrest.NewETags(etagBytes),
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
	engineCfg.RereadIssue = w.wakeIssueReconcile
	engineCfg.StepAgent = w.stepAgent
	engineCfg.ReadTotals = w.collectFactTotals
	engineCfg.FinalWriteCovers = w.finalWriteCovers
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
	w.retainedRelist = newRetainedRelist()
	w.admission.UseRetainedListingDrop(w.retainedRelist.dropped)
	w.useRankWake()
	w.handlers, w.reviewAppLogin = append(handlers, storedNotices{w}, workflowReportWake{w}, noticeEvents{w}), reviewAppLogin
	w.gatedSteps = cfg.Gates.Steps()
	if err := w.recordBoot(ctx, st, run, api.SettingsOf(cfg)); err != nil {
		return nil, err
	}
	if err := w.configureTaskWorkflow(cfg, client); err != nil {
		return nil, err
	}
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
	refused, leftOut, err := w.reconcileListing(ctx, issues, nil, true, nil)
	if err != nil {
		return err
	}
	w.oweListedWrites(leftOut)
	if err := w.readRankOrder(ctx); err != nil {
		return err
	}
	if len(refused) != 0 {
		w.log.Info("workflow: the boot's listing was older than an issue fact the daemon had applied for these issues, so it recorded nothing of them; each waits for its next event or the next boot",
			"issues", refused)
	}
	return nil
}

const (
	owedPassOrderLimit = 4 * time.Second
	listingOrderLimit  = time.Second
)

func (w *workflowRuntime) readOrderForPass(ctx context.Context, limit time.Duration) {
	limit = cmp.Or(w.orderReadLimit, limit)
	read, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if err := w.readRankOrder(read); err != nil && ctx.Err() == nil {
		w.log.Warn("could not read Dispatch's committed order before an admission pass, so the pass goes by the order the daemon has", "limit", limit, "error", err)
	}
}

func (w *workflowRuntime) readRankOrder(ctx context.Context) error {
	reader, ok := w.dispatch.(dispatch.RankOrderClient)
	if !ok {
		return nil
	}
	order, err := reader.RankOrder(ctx, w.dispatchProject)
	if dispatch.NoRouteAtV2(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read Dispatch's committed order of %s: %w", w.dispatchProject, err)
	}
	fact := intake.RankOrder{Project: order.Project, Revision: order.Revision, Keys: order.Keys}
	return store.TransactAdmission(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := w.admission.Apply(ctx, tx, fact)
		return err
	})
}

func (w *workflowRuntime) reconcileListing(ctx context.Context, issues []dispatch.IssueSummary, keep func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool, boot bool, watch *listingWatch) ([]string, map[string]listedWriteOwed, error) {
	return w.reconcileListingWithOptions(ctx, issues, keep, listingOptions{boot: boot, watch: watch})
}

type listingOptions struct {
	boot, repositoryRecovery bool
	watch                    *listingWatch
}

func (w *workflowRuntime) reconcileListingWithOptions(parent context.Context, issues []dispatch.IssueSummary, keep func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool, options listingOptions) ([]string, map[string]listedWriteOwed, error) {
	boot, watch := options.boot, options.watch
	ctx := parent
	if options.repositoryRecovery {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, w.callBounds().attempt)
		defer cancel()
	}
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
			if row, ok := watch.reads[summary.Key]; ok && row.LastSeq == fact.Seq {
				read := intake.ObservedIssue(row)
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
				change, moved, err := w.listingWrite(ctx, recorded, fact)
				if w.listedWriteLeftOut(summary.Key, err, reconcile, reconcile && !issueStale(*recorded, summary)) {
					leftOut[summary.Key] = listedWriteOwed{seq: summary.LastSeq, inWorkflow: record.InWorkflow(*recorded)}
					continue
				}
				if err != nil {
					return nil, nil, fmt.Errorf("prepare the write of the status the listing shows of %s for admission: %w", summary.Key, err)
				}
				if moved == 0 && listingReadmits(*recorded, fact) {
					w.log.Info("workflow: a listing re-admits no issue whose Dispatch event log proves no move back to todo; the retry after the boot reads it again",
						"issue", summary.Key, "listed", summary.LastSeq, "recorded", recorded.LastDispatchSeq)
					leftOut[summary.Key] = listedWriteOwed{seq: summary.LastSeq, inWorkflow: record.InWorkflow(*recorded)}
					continue
				}
				fact.TodoMoveSeq = moved
				attributeListedChange(&fact, change)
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
	var recoveryGeneration int64
	if options.repositoryRecovery {
		recoveryGeneration, err = w.stageRecoveryListing(parent, scope)
		if err != nil {
			return nil, nil, err
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, w.callBounds().attempt)
		defer cancel()
	}
	target, position, err := w.consumers.ReconcileDispatch(ctx)
	if err != nil {
		return nil, nil, err
	}
	var refused []string
	if err := store.TransactKept(ctx, w.pool, "reconcile admission", func(ctx context.Context, tx pgx.Tx) error {
		refused = nil
		ctx, settle := intake.OpenSettlers(ctx, w.handlers...)
		if boot {
			if err := w.records.AbandonDispatchRecovery(ctx, tx, w.dispatchProject); err != nil {
				return err
			}
			if _, err := w.takeDispatchRefill(ctx, tx, scope); err != nil {
				return err
			}
		}
		if options.repositoryRecovery {
			if err := w.records.PublishDispatchRecovery(ctx, tx, recoveryGeneration); err != nil {
				return err
			}
		} else if err := blockers.Reconcile(ctx, tx, w.records, w.dispatchProject, scope); err != nil {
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
	if boot {
		w.reclaimRecoveryOrOweIt(parent)
	}
	return refused, leftOut, nil
}

func attributeListedChange(fact *intake.DispatchIssue, change *intake.StatusChange) {
	if change == nil {
		return
	}
	fact.DaemonActor = change.DaemonActor
	fact.CancelledCloseSeq = change.CancelledCloseSeq
	fact.FoldedCloseSeq = change.FoldedCloseSeq
	if change.Actor.Person() {
		fact.StatusMoveSeq, fact.PersonActor = change.Seq, change.Person()
	}
	if change.Actor.Kind == "session" && !change.DaemonActor {
		fact.ActorSession, fact.StatusRole, fact.ManagingParentPark = change.Actor.ID, change.StatusRole, change.ManagingParentPark
		if change.Parks {
			fact.StatusMoveSeq = change.Seq
		}
	}
	if change.Requester != "" {
		fact.Requester, fact.StatusMoveSeq = change.Requester, change.Seq
	}
	if change.Parks {
		fact.ParkSeq = change.Seq
	}
}

const recoveryMirrorBatchSize = 1024

func (w *workflowRuntime) stageRecoveryListing(ctx context.Context, summaries []dispatch.IssueSummary) (int64, error) {
	if err := w.reclaimRecoveryListings(ctx); err != nil {
		return 0, err
	}
	keys := make([]string, len(summaries))
	for i, summary := range summaries {
		keys[i] = summary.Key
	}
	slices.Sort(keys)
	digest := sha256.New()
	if err := json.NewEncoder(digest).Encode(slices.Compact(keys)); err != nil {
		return 0, fmt.Errorf("encode the scope of repository recovery: %w", err)
	}
	listing := fmt.Sprintf("%x", digest.Sum(nil))
	var generation int64
	if err := w.recoveryMirrorTransaction(ctx, "prepare a Dispatch recovery generation", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		generation, err = w.records.BeginDispatchRecovery(ctx, tx, w.dispatchProject, listing)
		return err
	}); err != nil {
		return 0, err
	}
	for batch := range slices.Chunk(summaries, recoveryMirrorBatchSize) {
		if err := w.recoveryMirrorTransaction(ctx, "stage a Dispatch recovery batch", func(ctx context.Context, tx pgx.Tx) error {
			return blockers.StageRecovery(ctx, tx, w.records, generation, w.dispatchProject, batch)
		}); err != nil {
			return 0, fmt.Errorf("stage the Dispatch recovery batch beginning at %s: %w", batch[0].Key, err)
		}
	}
	return generation, nil
}

func (w *workflowRuntime) reclaimRecoveryListings(ctx context.Context) error {
	for {
		var reclaimed bool
		if err := w.recoveryMirrorTransaction(ctx, "reclaim a Dispatch recovery batch", func(ctx context.Context, tx pgx.Tx) error {
			var err error
			reclaimed, err = w.records.ReclaimDispatchRecovery(ctx, tx, w.dispatchProject, recoveryMirrorBatchSize)
			return err
		}); err != nil {
			return err
		}
		if !reclaimed {
			return nil
		}
	}
}

// reclaimRecoveryOrOweIt folds what a published generation still holds into the base tables, and
// where that fails leaves the remaining rows owed. The rows a copy left behind are in no listing
// and in no repository's recovery, so once the last repository settles nothing would list them
// again; the refresh loop retries the copy on its own instead (refreshRepositories).
func (w *workflowRuntime) reclaimRecoveryOrOweIt(ctx context.Context) {
	if err := w.reclaimRecoveryListings(ctx); err != nil {
		w.log.Warn("workflow: the daemon could not copy what a Dispatch recovery generation still holds into its base tables; it copies them again on its own",
			"error", err)
		w.oweRecoveryReclaim()
		return
	}
	w.clearRecoveryReclaimOwed()
}

// discardInterruptedRecovery ends a repository recovery this daemon's last run left unfinished. The
// boot listing has recorded everything Dispatch shows, so a generation still preparing carries
// nothing the record needs. BeginDispatchRecovery adopts the preparing generation of its project
// when the listing is the same, so a discard after this boot has started a recovery of its own
// could end that live staging. The discard therefore runs at boot alone, by project, before the
// daemon attaches and its refresher starts any recovery (admitAtBoot), and never by a remembered id.
func (w *workflowRuntime) discardInterruptedRecovery(ctx context.Context) error {
	return w.recoveryMirrorTransaction(ctx, "discard an interrupted Dispatch recovery", func(ctx context.Context, tx pgx.Tx) error {
		return w.records.AbandonDispatchRecovery(ctx, tx, w.dispatchProject)
	})
}

// admitAtBoot runs admission and reads the committed rank order, then records link debt and
// discards any interrupted recovery in separate boot steps. The listing retries on an
// unreachable Dispatch or NO_ROUTE. A temporary store failure in either later step retries
// that step without listing again. Boot waits for the discard because a generation left
// preparing would stay so for the life of the daemon. Retired generations leave in bounded
// batches, folding published rows into the base tables and deleting discarded rows. A failed
// batch is owed to the refresher.
func (w *workflowRuntime) admitAtBoot(probing context.Context, log *slog.Logger, bound time.Duration) error {
	var listed []dispatch.IssueSummary
	admitListing := func(ctx context.Context) error {
		var err error
		listed, err = w.admitBootListing(ctx)
		return err
	}
	if err := bootprobe.Run(probing, "list Dispatch issues for admission", readinessRetry, log,
		readinessAttempt(admitListing, bound, func(err error) bool {
			return dispatch.Unreachable(err) || dispatch.NoRouteAtV2(err)
		})); err != nil {
		return err
	}
	noteLinks := func(ctx context.Context) error { return w.noteListedLinksOwed(ctx, listed) }
	retryLinkNotes := func(err error) bool {
		lockUnavailable := fault.SQLState(err) == "55P03"
		return lockUnavailable || transientStoreWrite(err)
	}
	if err := bootprobe.Run(probing, "record link debt from the boot listing", readinessRetry, log,
		readinessAttempt(noteLinks, bound, retryLinkNotes)); err != nil {
		return err
	}
	if err := bootprobe.Run(probing, "discard an interrupted Dispatch recovery", readinessRetry, log,
		readinessAttempt(w.discardInterruptedRecovery, bound, transientStoreWrite)); err != nil {
		return err
	}
	w.reclaimRecoveryOrOweIt(probing)
	return nil
}

func transientStoreWrite(err error) bool {
	return fault.Postgres(fault.Transact, err).Class == fault.Transient
}

func (w *workflowRuntime) oweRecoveryReclaim() {
	w.recoveryReclaimMu.Lock()
	defer w.recoveryReclaimMu.Unlock()
	w.recoveryReclaimOwed = true
}

func (w *workflowRuntime) clearRecoveryReclaimOwed() {
	w.recoveryReclaimMu.Lock()
	defer w.recoveryReclaimMu.Unlock()
	w.recoveryReclaimOwed = false
}

func (w *workflowRuntime) owesRecoveryReclaim() bool {
	w.recoveryReclaimMu.Lock()
	defer w.recoveryReclaimMu.Unlock()
	return w.recoveryReclaimOwed
}

func (w *workflowRuntime) retryRecoveryReclaimOnce(ctx context.Context) {
	if !w.owesRecoveryReclaim() {
		return
	}
	w.reclaimRecoveryOrOweIt(ctx)
}

func (w *workflowRuntime) recoveryMirrorTransaction(ctx context.Context, what string, write func(context.Context, pgx.Tx) error) error {
	attempt, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
	defer cancel()
	return store.TransactScoped(attempt, w.pool, what, treelock.Exclusive(), write)
}

func (w *workflowRuntime) takeDispatchRefill(ctx context.Context, tx pgx.Tx, listed []dispatch.IssueSummary) (bool, error) {
	seqs := make(map[string]int64, len(listed))
	for _, summary := range listed {
		if summary.LastSeq > 0 {
			seqs[summary.Key] = max(seqs[summary.Key], summary.LastSeq)
		}
	}
	removed, refilled, err := w.records.TakeDispatchRefill(ctx, tx, w.dispatchProject, seqs)
	if err != nil || !refilled {
		return false, err
	}
	inListing := make(map[string]bool, len(listed))
	for _, summary := range listed {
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
			"project", w.dispatchProject, "removed", len(removed), "written", len(listed), "removedUnlisted", unlisted)
	})
	return true, nil
}

type listingWatch struct {
	before, after map[string]*record.Issue
	reads         map[string]dispatch.Issue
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
