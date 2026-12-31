package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const readHeaderTimeout = 10 * time.Second

const stateReadBound = 60 * time.Second

type Options struct {
	WorkerStream         http.Handler
	State                StateSource
	StateTransactions    store.TxPool
	StateReadBound       time.Duration
	ConsumerLag          func(ctx context.Context) []intake.ConsumerLag
	Intake               GiveUps
	Supervisor           Supervisor
	AwaitStream          func(ctx context.Context, token claim.Token)
	PodUpdateRounds      func() PodUpdateRounds
	RequestPodUpdate     func(ctx context.Context, issue string) (PodUpdateResponse, error)
	BootTokens           *BootTokens
	Project              string
	DispatchProject      string
	OperatorToken        string
	StateToken           string
	Controller           ControllerStore
	Steps                []record.DesignStep
	Deployment           plan.Deployment
	ProductionCheckRole  *string
	RepositoryRoles      func(ctx context.Context, issue string, names []string) ([]plan.PlanRole, map[string]plan.Refusal, error)
	ControllerRepository func(ctx context.Context) (ControllerRepository, error)
	ControllerSkills     func() []RepositorySkillFile
	ControllerLaunched   bool
	ControllerRegistered func(ctx context.Context, c supervise.Claim)
	PluginRelaunchable   bool
	NoPluginInstall      func(c supervise.Claim) bool
	Backend              func(role claim.Role) runtime.Backend
	AgentRun             func(claim.Token, uint64) bool
	AgentOrders          AgentOrders
	Ready                func() bool
	Stopping             context.Context
	ProjectReleaseHolds  func() bool
	ProjectRelease       ProjectRelease
	Drained              context.Context
	Decisions            *RouteDecisions
	Log                  *slog.Logger
	Tokens               appauth.Source
	Served               func(ghrepo.Repository) bool
	RepositoryVisibility RepositoryVisibilityReader
	RepositoryRenames    ghrepo.Renames
	Serving              func(recorded ghrepo.Repository) ghrepo.Repository
	PrivateNameRulesFile string
	LeakCheck            leakguard.Setting
	Releaser             store.TreeReleaser
	Trees                TreeLifecycles
	Experiments          []config.Experiment
	ExperimentSource     func(uint64) (uint64, error)
	Now                  func() time.Time
	GitHubAPI            string
	Grants               *credential.Grants
	Pool                 *store.Pool
	Handlers             []intake.Handler
	PrepareRepository    func(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error)
	RepositoryUnread     func(resolved string) bool
	AwaitRecovery        func(repo, tree, child, parent string) bool
	Record               record.Store
	Dispatch             dispatch.Client
	TakeTask             TaskTaker
	ClaimReady           func(c supervise.Claim)
	ClaimRegistered      func(c supervise.Claim)
	HandoffCompleted     func(issue, task string)
	WorkingCopyArg       func(issue record.Issue, branch string) string
	PromptAgents         []string
	CapabilityReported   func(ctx context.Context, c supervise.Claim, report capabilities.Report)
	RoleHoldersChanged   func(ctx context.Context, c supervise.Claim) error
	ClaimActivity        ClaimActivityStore
	OnCapacityRefusal    func(claim string, status int, at, received time.Time)
	CapacityRefusalNow   func() time.Time
	GateRegistrationRead func(ctx context.Context, issue string)
	WakeTaskIssue        func(ctx context.Context, issue string) error
	TaskRetryIssues      func(ctx context.Context, token claim.Token) ([]string, error)
	ReconcilesTaskIssue  func(issue string) bool
	EndStoppedTaskLaunch func(ctx context.Context, token claim.Token, launch claim.TaskLaunch, proof claim.TaskLaunchProof, stop int64, stopped bool, generation uint64) error
	Acceptance           AcceptanceJudge
	ClaimTasks           ClaimTaskReader
	ClaimTaskWorkingCopy func(context.Context, supervise.Claim, string) (string, error)
	TaskDeliveryCheck    func(context.Context, dispatch.TaskWorkflowClient, supervise.Claim, claim.TaskLaunch) error
	Completions          workflowcore.CompletionRunner
	IssueLocks           *issuelock.Locks
	Pause                PauseService
	P0BoundConfigured    *int
}

type TreeLifecycles interface {
	OpenOperatorTreeLifecycle(ctx context.Context, project, tree string,
		created func(ctx context.Context, tx pgx.Tx) error) (treelifecycle.Lifecycle, error)
	ReserveOperatorTreeCleanup(ctx context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error)
	CleanupReservedTree(ctx context.Context, project, tree string, epoch uint64, releaser store.TreeReleaser) error
}

type ClaimActivityStore interface {
	PutClaimActivity(ctx context.Context, token claim.Token, generation uint64, activity claim.SessionActivity) (bool, error)
}

type AcceptanceJudge interface {
	SignOffRefusal(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (*intake.Refusal, error)
	CloseRootRefusal(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (*intake.Refusal, error)
}

type server struct {
	state                    StateSource
	stateTransactions        store.TxPool
	stateBound               time.Duration
	consumerLag              func(ctx context.Context) []intake.ConsumerLag
	giveUps                  GiveUps
	supervisor               Supervisor
	awaitStream              func(ctx context.Context, token claim.Token)
	podUpdateRounds          func() PodUpdateRounds
	requestPodUpdate         func(ctx context.Context, issue string) (PodUpdateResponse, error)
	bootTokens               *BootTokens
	project                  string
	dispatchProject          string
	operatorSet              bool
	operatorHash             [sha256.Size]byte
	stateTokenSet            bool
	stateTokenHash           [sha256.Size]byte
	controller               ControllerStore
	steps                    []record.DesignStep
	deployment               plan.Deployment
	productionCheckRole      *string
	repositoryRoles          func(ctx context.Context, issue string, names []string) ([]plan.PlanRole, map[string]plan.Refusal, error)
	controllerRepository     func(ctx context.Context) (ControllerRepository, error)
	controllerSkills         func() []RepositorySkillFile
	controllerLaunched       bool
	controllerRegistered     func(ctx context.Context, c supervise.Claim)
	pluginRelaunchable       bool
	noPluginInstall          func(c supervise.Claim) bool
	backend                  func(role claim.Role) runtime.Backend
	agentRun                 func(claim.Token, uint64) bool
	agentOrders              AgentOrders
	controllerMu             sync.Mutex
	tokens                   appauth.Source
	served                   func(ghrepo.Repository) bool
	renames                  ghrepo.Renames
	serving                  func(recorded ghrepo.Repository) ghrepo.Repository
	repositoryVisibilityRead RepositoryVisibilityReader
	githubAPI                string
	privateNameRulesFile     string
	leakCheck                leakguard.Setting
	grants                   *credential.Grants
	releaser                 store.TreeReleaser
	trees                    TreeLifecycles
	experiments              []config.Experiment
	source                   func(uint64) (uint64, error)
	now                      func() time.Time
	pool                     *store.Pool
	handlers                 []intake.Handler
	prepare                  func(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error)
	unread                   func(resolved string) bool
	await                    func(repo, tree, child, parent string) bool
	records                  record.Store
	dispatch                 dispatch.Client
	taskTaker                TaskTaker
	claimReady               func(c supervise.Claim)
	claimRegistered          func(c supervise.Claim)
	handoffCompleted         func(issue, task string)
	workingCopyArg           func(issue record.Issue, branch string) string
	promptAgents             []string
	capabilityReported       func(ctx context.Context, c supervise.Claim, report capabilities.Report)
	roleHoldersChanged       func(ctx context.Context, c supervise.Claim) error
	claimActivity            ClaimActivityStore
	onCapacityRefusal        func(claim string, status int, at, received time.Time)
	capacityRefusalNow       func() time.Time
	gateRead                 func(ctx context.Context, issue string)
	wakeTaskIssue            func(ctx context.Context, issue string) error
	taskRetryIssues          func(ctx context.Context, token claim.Token) ([]string, error)
	reconcilesTaskIssue      func(issue string) bool
	endStoppedTaskLaunch     func(ctx context.Context, token claim.Token, launch claim.TaskLaunch, proof claim.TaskLaunchProof, stop int64, stopped bool, generation uint64) error
	acceptance               AcceptanceJudge
	claimTasks               ClaimTaskReader
	claimTaskWorkingCopy     func(context.Context, supervise.Claim, string) (string, error)
	taskDeliveryCheck        func(context.Context, dispatch.TaskWorkflowClient, supervise.Claim, claim.TaskLaunch) error
	completions              workflowcore.CompletionRunner
	reportCompletion         completionWork
	issueLocks               *issuelock.Locks
	reviewSubmissions        issuelock.Locks
	pause                    PauseService
	p0BoundConfigured        *int
	readiness                func() bool
	stopping                 context.Context
	drained                  context.Context
	decisions                *RouteDecisions
	releaseHolds             func() bool
	projectRelease           ProjectRelease
	log                      *slog.Logger
	otherViews               otherViewWarnings
}

func NewServer(bind string, port int, opts Options) *http.Server {
	s := newServer(opts)
	mux := http.NewServeMux()
	for _, route := range s.routes() {
		mux.HandleFunc(route.pattern, route.handler)
	}
	if opts.WorkerStream != nil {
		mux.Handle("GET "+transport.Path, opts.WorkerStream)
	}
	handler := trackTransactions(noteRequesters(mux))
	return &http.Server{
		Addr:              net.JoinHostPort(bind, strconv.Itoa(port)),
		Handler:           statingContract{handler: handler},
		ReadHeaderTimeout: readHeaderTimeout,
	}
}

func newServer(opts Options) *server {
	completion := reportWork(opts)
	if opts.CapacityRefusalNow == nil {
		opts.CapacityRefusalNow = completion.now
	}
	if opts.Deployment.Roles == nil {
		opts.Deployment.Roles = plan.BuiltinRoles()
	}
	served := opts.Served
	if served == nil {
		served = func(ghrepo.Repository) bool { return false }
	}
	s := &server{
		state:                    opts.State,
		stateTransactions:        opts.StateTransactions,
		stateBound:               opts.StateReadBound,
		consumerLag:              opts.ConsumerLag,
		giveUps:                  opts.Intake,
		supervisor:               opts.Supervisor,
		awaitStream:              opts.AwaitStream,
		podUpdateRounds:          opts.PodUpdateRounds,
		requestPodUpdate:         opts.RequestPodUpdate,
		bootTokens:               opts.BootTokens,
		project:                  opts.Project,
		dispatchProject:          opts.DispatchProject,
		controller:               opts.Controller,
		steps:                    opts.Steps,
		deployment:               opts.Deployment,
		productionCheckRole:      opts.ProductionCheckRole,
		repositoryRoles:          opts.RepositoryRoles,
		controllerRepository:     opts.ControllerRepository,
		controllerSkills:         opts.ControllerSkills,
		controllerLaunched:       opts.ControllerLaunched,
		controllerRegistered:     opts.ControllerRegistered,
		pluginRelaunchable:       opts.PluginRelaunchable,
		noPluginInstall:          opts.NoPluginInstall,
		backend:                  opts.Backend,
		agentRun:                 opts.AgentRun,
		agentOrders:              opts.AgentOrders,
		tokens:                   opts.Tokens,
		served:                   served,
		renames:                  opts.RepositoryRenames,
		serving:                  completion.serving,
		repositoryVisibilityRead: opts.RepositoryVisibility,
		githubAPI:                opts.GitHubAPI,
		privateNameRulesFile:     opts.PrivateNameRulesFile,
		leakCheck:                opts.LeakCheck,
		releaser:                 opts.Releaser,
		trees:                    opts.Trees,
		experiments:              opts.Experiments,
		source:                   opts.ExperimentSource,
		now:                      completion.now,
		grants:                   opts.Grants,
		pool:                     opts.Pool,
		handlers:                 opts.Handlers,
		prepare:                  opts.PrepareRepository,
		unread:                   opts.RepositoryUnread,
		await:                    opts.AwaitRecovery,
		records:                  completion.records,
		dispatch:                 opts.Dispatch,
		taskTaker:                opts.TakeTask,
		claimReady:               opts.ClaimReady,
		claimRegistered:          opts.ClaimRegistered,
		handoffCompleted:         opts.HandoffCompleted,
		workingCopyArg:           completion.workingCopyArg,
		promptAgents:             opts.PromptAgents,
		capabilityReported:       opts.CapabilityReported,
		roleHoldersChanged:       opts.RoleHoldersChanged,
		claimActivity:            opts.ClaimActivity,
		onCapacityRefusal:        opts.OnCapacityRefusal,
		capacityRefusalNow:       opts.CapacityRefusalNow,
		gateRead:                 opts.GateRegistrationRead,
		wakeTaskIssue:            opts.WakeTaskIssue,
		taskRetryIssues:          opts.TaskRetryIssues,
		reconcilesTaskIssue:      opts.ReconcilesTaskIssue,
		endStoppedTaskLaunch:     opts.EndStoppedTaskLaunch,
		acceptance:               opts.Acceptance,
		claimTasks:               opts.ClaimTasks,
		claimTaskWorkingCopy:     opts.ClaimTaskWorkingCopy,
		taskDeliveryCheck:        opts.TaskDeliveryCheck,
		completions:              opts.Completions,
		issueLocks:               cmp.Or(opts.IssueLocks, &issuelock.Locks{}),
		pause:                    opts.Pause,
		p0BoundConfigured:        opts.P0BoundConfigured,
		readiness:                opts.Ready,
		log:                      completion.log,
		stopping:                 completion.stopping,
		drained:                  opts.Drained,
		decisions:                opts.Decisions,
		releaseHolds:             opts.ProjectReleaseHolds,
		projectRelease:           opts.ProjectRelease,
	}
	if opts.OperatorToken != "" {
		s.operatorSet, s.operatorHash = true, sha256.Sum256([]byte(opts.OperatorToken))
	}
	if opts.StateToken != "" {
		s.stateTokenSet, s.stateTokenHash = true, sha256.Sum256([]byte(opts.StateToken))
	}
	if s.stateBound == 0 {
		s.stateBound = stateReadBound
	}
	if s.source == nil {
		s.source = experiment.CryptoSource
	}
	if s.grants == nil {
		s.grants = credential.New(nil)
	}
	if s.drained == nil {
		s.drained = context.Background()
	}
	if s.decisions == nil {
		s.decisions = NewRouteDecisions()
	}

	completion.waitForRequester = s.waitForRequester
	s.reportCompletion = completion
	return s
}

const daemonContractHeader = dispatch.DaemonContractHeader

type statingContract struct {
	handler http.Handler
}

func (s statingContract) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(daemonContractHeader, strconv.Itoa(DaemonAPIVersion()))
	s.handler.ServeHTTP(w, r)
}

type route struct {
	pattern string
	handler http.HandlerFunc
}

func (s *server) routes() []route {
	return []route{
		{"GET /legion/v1/state", s.stateReader(s.stateRoute)},
		{"GET /legion/v1/issues/{key}/record", s.stateReader(s.issueRecordRoute)},
		{"GET /healthz", s.healthRoute},
		{"GET /readyz", s.readyz},

		{"POST /legion/v1/claims/register", s.register},
		{"POST /legion/v1/claims/ready", s.ready},
		{"POST /legion/v1/claims/ready-for-update", s.readyForUpdate},
		{"POST /legion/v1/claims/exit", s.exit},
		{"POST /legion/v1/claims/turn-outcome", s.turnOutcome},
		{"POST /legion/v1/claims/activity", s.activity},
		{"POST /legion/v1/claims/owed", s.claimOwed},
		{"POST /legion/v1/claims/task", s.claimTask},
		{"POST /legion/v1/claims/wait", s.wait},
		{"POST /legion/v1/claims/wait-news", s.waitNews},
		{"POST /legion/v1/claims/release-records", s.removedReleaseRecordsRoute},
		{"POST /legion/v1/repositories/visibility", s.repositoryVisibility},
		{"POST /legion/v1/grants", s.grant},
		{"POST /legion/v1/controller/secret", s.controllerSecret},
		{"POST /legion/v1/controller/github-credential", s.controllerGitHubCredential},
		{"POST /legion/v1/controller/notice", s.controllerNoticeRead},
		{"POST /legion/v1/handoff/complete", s.handoffComplete},
		{"POST /legion/v1/reviews/submit", s.submitReview},
		{"POST /legion/v1/issues/pod-update", s.issuePodUpdate},
		{"POST /legion/v1/claims/fresh-session", s.claimFreshSession},
		{"POST /legion/v1/claims/compact", s.claimCompact},
		{"POST " + cancelTurnPath, s.claimCancelTurn},
		{"POST /legion/v1/agents/stop", s.stopAgent},
		{"POST /legion/v1/agents/retry", s.retryAgent},
		{"POST /legion/v1/agents/suspend", s.removedSuspensionRoute},
		{"POST /legion/v1/agents/resume", s.removedSuspensionRoute},
		{"POST /legion/v1/gates/register", s.gateRegister},
		{"POST /legion/v1/plans/register", s.registerPlan},
		{"POST " + taskTakePath, s.takeTask},
		{"POST /legion/v1/tasks/stop", s.removedTaskStopRoute},
		{"POST /legion/v1/phase/backward", s.phaseBackward},
		{"POST /legion/v1/phase/retry", s.removedRetryRoute},
		{"POST /legion/v1/escalations", s.escalate},
		{"POST /legion/v1/stall/stopped", s.stallStopped},
		{"POST /legion/v1/signoff", s.signOff},
		{"POST /legion/v1/roots/close", s.closeRoot},
		{"POST /legion/v1/defects/report", s.reportDefect},
		{"POST /legion/v1/defects/withdraw", s.withdrawDefect},
		{"POST /legion/v1/children/park", s.removedChildRoute},
		{"POST /legion/v1/issues/status", s.removedStatusRoute},
		{"POST /legion/v1/waves/release", s.removedWaveReleaseRoute},
		{"POST /legion/v1/children/rerun", s.removedChildRerunRoute},
		{"POST /legion/v1/reviews/assign", s.reviewAssign},
		{"POST /legion/v1/intake/replay", s.intakeReplay},
		{"POST /legion/v1/intake/discard", s.intakeDiscard},
		{"POST /legion/v1/project/pause", s.projectPause},
		{"POST /legion/v1/project/resume", s.projectResume},
		{"POST /legion/v1/project/p0-bound", s.projectP0Bound},
		{"POST /legion/v1/project/p0-bound/clear", s.projectP0BoundClear},
		{"POST " + checkRescheduleRoute, s.controllerCheckReschedule},

		{"POST /legion/v1/operator/claims", s.operator(s.spawn)},
		{"GET /legion/v1/operator/claims", s.operator(s.list)},
		{"POST /legion/v1/operator/claims/{token}/deliver", s.operator(s.claimRequest("deliver", s.deliverEvent, s.startedStatus))},
		{"POST /legion/v1/operator/claims/{token}/suspend", s.removedSuspensionRoute},
		{"POST /legion/v1/operator/claims/{token}/resume", s.removedSuspensionRoute},
		{"POST /legion/v1/operator/claims/{token}/stop", s.operator(s.claimRequest("stop", stopEvent, s.answeredStatus))},
		{"POST /legion/v1/operator/claims/{token}/retry", s.operator(s.retryClaim)},
		{"POST /legion/v1/operator/claims/{token}/compact", s.operator(s.compactClaim)},
		{"POST /legion/v1/operator/claims/{token}/forget-session", s.removedSuspensionRoute},
		{"POST /legion/v1/operator/claims/{token}/release-names", s.operator(s.releaseNames)},
		{"POST /legion/v1/operator/claims/{token}/close", s.operator(s.closeTree)},
		{"POST /legion/v1/operator/intake/replay", s.operator(s.operatorIntakeReplay)},
		{"POST /legion/v1/operator/intake/discard", s.operator(s.operatorIntakeDiscard)},
		{"POST /legion/v1/operator/project/pause", s.operator(s.operatorProjectPause)},
		{"POST /legion/v1/operator/project/resume", s.operator(s.operatorProjectResume)},
		{"POST " + ProjectReleaseRoute, s.operator(s.startProjectRelease)},
		{"GET " + ProjectReleaseRoute, s.operator(s.readProjectRelease)},
		{"POST /legion/v1/operator/project/p0-bound", s.operator(s.operatorProjectP0Bound)},
		{"POST /legion/v1/operator/project/p0-bound/clear", s.operator(s.operatorProjectP0BoundClear)},
		{"POST " + OperatorCheckRescheduleRoute, s.operator(s.operatorCheckReschedule)},

		{"/", s.noRoute},
	}
}

func (s *server) noRoute(w http.ResponseWriter, r *http.Request) {
	s.refuse(w, r, http.StatusNotFound, "no route")
}

func trackTransactions(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(pg.Track(r.Context(), pg.ClassAPI)))
	})
}

func (s *server) readyz(w http.ResponseWriter, r *http.Request) {
	switch {
	case s.stopping.Err() != nil:
		s.writeUnparsedAnswer(w, r, http.StatusServiceUnavailable, map[string]string{"status": "stopping"})
	case s.readiness != nil && !s.readiness():
		s.writeUnparsedAnswer(w, r, http.StatusServiceUnavailable,
			map[string]string{"status": "starting", "waitingFor": "the daemon to serve"})
	default:
		s.writeUnparsedAnswer(w, r, http.StatusOK, map[string]string{"status": "ok"})
	}
}

func (s *server) decision(r *http.Request, token claim.Token) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	stop := context.AfterFunc(s.drained, cancel)
	ended := s.decisions.begin([]claim.Token{token})
	return ctx, func() {
		ended()
		stop()
		cancel()
	}
}

type RouteDecisions struct {
	mu     sync.Mutex
	claims map[claim.Token]int
}

func NewRouteDecisions() *RouteDecisions {
	return &RouteDecisions{claims: map[claim.Token]int{}}
}

func (d *RouteDecisions) Holds(token claim.Token) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.claims[token] > 0
}

func (d *RouteDecisions) begin(tokens []claim.Token) func() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, token := range tokens {
		d.claims[token]++
	}
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, token := range tokens {
			if d.claims[token]--; d.claims[token] == 0 {
				delete(d.claims, token)
			}
		}
	}
}

func (s *server) logFailure(msg string, args ...any) {
	s.logFailureAt(slog.LevelError, msg, args...)
}

func (s *server) logFailureAt(level slog.Level, msg string, args ...any) {
	if s.stopping.Err() != nil {
		level = slog.LevelInfo
	}
	s.log.Log(context.Background(), level, msg, args...)
}

func (s *server) logRequestFailure(r *http.Request, err error, msg string, args ...any) {
	logFailureForRequest(s.log, s.stopping, r.Context(), err, msg, args...)
}

func logFailureForRequest(logger *slog.Logger, stopping, request context.Context, err error, msg string, args ...any) {
	args = append(args, "error", err)
	if ended := request.Err(); ended != nil && errors.Is(err, ended) {
		logger.Warn(msg, args...)
		return
	}
	level := slog.LevelError
	if stopping != nil && stopping.Err() != nil {
		level = slog.LevelInfo
	}
	logger.Log(context.Background(), level, msg, args...)
}

const recordNotFound = "RECORD_NOT_FOUND"

func (s *server) issueRecordRoute(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if storetext.Changes(key) {
		s.writeFailure(w, r, http.StatusNotFound, recordNotFound, "The daemon has no record for "+key)
		return
	}
	issue, recorded, ok := s.recordState(w, r, key, claim.Token(r.URL.Query().Get("claim")))
	if !ok {
		return
	}
	if !recorded {
		s.writeFailure(w, r, http.StatusNotFound, recordNotFound, "The daemon has no record for "+key)
		return
	}
	s.writeAnswer(w, r, AnswerIssueRecord, http.StatusOK, issue)
}

func (s *server) describeCompletion(ctx context.Context, tx pgx.Tx, issue *Issue, key string, named claim.Token) error {
	c, found, err := s.state.Claim(ctx, tx, named)
	if err != nil || !found || c.Project != s.project || c.Issue != key || !claim.IsRole(c.Role) {
		return err
	}
	stored, err := s.records.Issue(ctx, tx, key)
	if err != nil || stored == nil {
		return err
	}
	position, err := s.completionStanding(ctx, tx, stored, c.Token, &c)
	if err != nil {
		return err
	}
	of, run := selectCompletion(position, &c, c.Token)
	retroReport := run > 0
	issue.CompletionRetroReport = &retroReport
	issue.CompletionPhase = of
	return nil
}

type Health struct {
	Status  string `json:"status"`
	Project string `json:"project"`
}

func (s *server) healthRoute(w http.ResponseWriter, r *http.Request) {
	s.writeAnswer(w, r, AnswerHealth, http.StatusOK, Health{Status: "ok", Project: s.project})
}
