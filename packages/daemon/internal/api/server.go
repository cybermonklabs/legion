package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const readHeaderTimeout = 10 * time.Second

const stateReadBound = 60 * time.Second

// Options are what the routes answer from.
type Options struct {
	State                   StateSource
	StateTransactions       store.TxPool
	StateReadBound          time.Duration
	ConsumerLag             func(ctx context.Context) []intake.ConsumerLag
	Intake                  GiveUps
	Supervisor              Supervisor
	AwaitStream             func(ctx context.Context, token claim.Token)
	StreamPoint             func(ctx context.Context) (intake.StreamPoint, error)
	PodUpdateRounds         func() PodUpdateRounds
	RequestPodUpdate        func(ctx context.Context, issue string) (PodUpdateResponse, error)
	BootTokens              *BootTokens
	Project                 string
	DispatchProject         string
	OperatorToken           string
	StateToken              string
	Controller              ControllerStore
	Steps                   []record.DesignStep
	Deployment              plan.Deployment
	ControllerRepository    func(ctx context.Context) (ControllerRepository, error)
	ControllerSkills        func() []RepositorySkillFile
	ControllerLaunched      bool
	PluginRelaunchable      bool
	NoPluginInstall         func(ctx context.Context, c supervise.Claim) (bool, error)
	Backend                 func(ctx context.Context, issue string, role claim.Role) (runtime.Backend, error)
	CallerPod               func(addr netip.Addr) (runtime.CallerPod, bool)
	Ready                   func() bool
	Stopping                context.Context
	ProjectReleaseHolds     func() bool
	ProjectRelease          ProjectRelease
	Drained                 context.Context
	Decisions               *RouteDecisions
	Log                     *slog.Logger
	Tokens                  appauth.Source
	Served                  func(ghrepo.Repository) bool
	RepositoryVisibility    RepositoryVisibilityReader
	RepositoryRenames       ghrepo.Renames
	Serving                 func(recorded ghrepo.Repository) ghrepo.Repository
	Releaser                store.TreeReleaser
	Trees                   TreeLifecycles
	Experiments             []config.Experiment
	ExperimentSource        func(uint64) (uint64, error)
	Now                     func() time.Time
	GitHubAPI               string
	Grants                  *credential.Grants
	Pool                    *store.Pool
	Handlers                []intake.Handler
	PrepareRepository       func(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error)
	RepositoryUnread        func(resolved string) bool
	AwaitRecovery           func(repo, tree, child, parent string) bool
	Record                  record.Store
	Dispatch                dispatch.Client
	ClaimReady              func(c supervise.Claim)
	HandoffCompleted        func(issue, task string)
	ConfirmReportedMerge    func(ctx context.Context, pr record.PullRequest, head, mergeCommit string) (bool, error)
	WorkingCopyArg          func(issue record.Issue, branch string) string
	PromptAgents            []string
	CapabilityReported      func(ctx context.Context, c supervise.Claim, report capabilities.Report)
	RoleHoldersChanged      func(ctx context.Context, c supervise.Claim) error
	ReleaseRecords          ReleaseRecordStore
	ClaimActivity           ClaimActivityStore
	GateRegistrationRead    func(ctx context.Context, issue string)
	AfterSignOffStatusWrite func(ctx context.Context, issue string)
	AcceptanceRetryWait     time.Duration
	Acceptance              AcceptanceJudge
	Completions             workflowcore.CompletionRunner
	IssueLocks              *issuelock.Locks
	StatusWriteRead         func(ctx context.Context, route, issue string)
	Pause                   PauseService
	P0BoundConfigured       *int
	PodReleases             PodReleaseConfirmer
	IssuePods               runtime.IssuePodReader
}

// TreeLifecycles is the store's durable tree barrier (store.Store) as the operator routes use it:
// an operator root opens its tree's lifecycle before its claim is stored, and the tree's close
// reserves the tree's cleanup, then finishes it once every claim of the tree has retired. The
// open's created runs in the open's own transaction where it created the tree's row, and is where
// the tree's experiments are drawn (store.Store.OpenOperatorTreeLifecycle).
type TreeLifecycles interface {
	OpenOperatorTreeLifecycle(ctx context.Context, project, tree string,
		created func(ctx context.Context, tx pgx.Tx) error) (treelifecycle.Lifecycle, error)
	ReserveOperatorTreeCleanup(ctx context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error)
	CleanupReservedTree(ctx context.Context, project, tree string, epoch uint64, releaser store.TreeReleaser) error
}

// ReleaseRecordStore is the store's idle-release records (store.Store) as the claim route reads
// them: every release, resume and hold of the project recorded at or after a time.
type ReleaseRecordStore interface {
	PodReleaseRecords(ctx context.Context, project string, since time.Time) (store.PodReleaseRecords, error)
}

// ClaimActivityStore is the store's write of a session's activity report (store.Store) as the
// claim route makes it: the report lives on the claim's row and nowhere in the claim's machine,
// so the route reaches it here rather than through the daemon's pool. It writes only onto the
// launch generation names and answers whether the store holds the claim at that launch at all;
// a report older than the one recorded is dropped and still answers true.
type ClaimActivityStore interface {
	PutClaimActivity(ctx context.Context, token claim.Token, generation uint64, activity claim.SessionActivity) (bool, error)
}

// AcceptanceJudge is the workflow's judgement of the two acts that accept or close an issue
// (workflow.Engine's SignOffRefusal and CloseRootRefusal), each read in the transaction it is
// handed and never written: the refusal the act's fact meets as the daemon records the issue now,
// nil where it is taken, the fences of the architect's request (its claim, generation and run)
// among it. SignOffRefusal also says whether the sign-off accepts the issue: only such a sign-off
// writes retro in Dispatch ahead of its fact.
type AcceptanceJudge interface {
	SignOffRefusal(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (refusal *intake.Refusal, accepts bool, err error)
	CloseRootRefusal(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (*intake.Refusal, error)
}

type server struct {
	state                     StateSource
	stateTransactions         store.TxPool
	stateBound                time.Duration
	consumerLag               func(ctx context.Context) []intake.ConsumerLag
	giveUps                   GiveUps
	callerPod                 func(addr netip.Addr) (runtime.CallerPod, bool)
	supervisor                Supervisor
	awaitStream               func(ctx context.Context, token claim.Token)
	streamPoint               func(ctx context.Context) (intake.StreamPoint, error)
	podUpdateRounds           func() PodUpdateRounds
	requestPodUpdate          func(ctx context.Context, issue string) (PodUpdateResponse, error)
	bootTokens                *BootTokens
	project                   string
	dispatchProject           string
	operatorSet               bool
	operatorHash              [sha256.Size]byte
	stateTokenSet             bool
	stateTokenHash            [sha256.Size]byte
	controller                ControllerStore
	steps                     []record.DesignStep
	deployment                plan.Deployment
	controllerRepository      func(ctx context.Context) (ControllerRepository, error)
	controllerSkills          func() []RepositorySkillFile
	controllerLaunched        bool
	pluginRelaunchable        bool
	noPluginInstall           func(ctx context.Context, c supervise.Claim) (bool, error)
	backend                   func(ctx context.Context, issue string, role claim.Role) (runtime.Backend, error)
	controllerMu              sync.Mutex
	tokens                    appauth.Source
	served                    func(ghrepo.Repository) bool
	renames                   ghrepo.Renames
	serving                   func(recorded ghrepo.Repository) ghrepo.Repository
	repositoryVisibilityRead  RepositoryVisibilityReader
	githubAPI                 string
	grants                    *credential.Grants
	releaser                  store.TreeReleaser
	trees                     TreeLifecycles
	experiments               []config.Experiment
	source                    func(uint64) (uint64, error)
	now                       func() time.Time
	pool                      *store.Pool
	handlers                  []intake.Handler
	prepare                   func(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error)
	unread                    func(resolved string) bool
	await                     func(repo, tree, child, parent string) bool
	records                   record.Store
	dispatch                  dispatch.Client
	claimReady                func(c supervise.Claim)
	handoffCompleted          func(issue, task string)
	confirmReportedMerge      func(context.Context, record.PullRequest, string, string) (bool, error)
	workingCopyArg            func(issue record.Issue, branch string) string
	promptAgents              []string
	capabilityReported        func(ctx context.Context, c supervise.Claim, report capabilities.Report)
	roleHoldersChanged        func(ctx context.Context, c supervise.Claim) error
	releaseRecordStore        ReleaseRecordStore
	claimActivity             ClaimActivityStore
	gateRead                  func(ctx context.Context, issue string)
	signOffWritten            func(ctx context.Context, issue string)
	statusWriteRead           func(ctx context.Context, route, issue string)
	acceptanceRetryWait       time.Duration
	acceptance                AcceptanceJudge
	completions               workflowcore.CompletionRunner
	issueLocks                *issuelock.Locks
	reviewSubmissions         issuelock.Locks
	pause                     PauseService
	p0BoundConfigured         *int
	podReleases               PodReleaseConfirmer
	issuePods                 runtime.IssuePodReader
	readiness                 func() bool
	stopping                  context.Context
	drained                   context.Context
	decisions                 *RouteDecisions
	releaseHolds              func() bool
	projectRelease            ProjectRelease
	log                       *slog.Logger
	otherViews                otherViewWarnings
	beforeForgetSessionHandle func()
	beforeFreshSessionResume  func()
}

// NewServer builds the daemon's HTTP server on bind:port, the configured address: every interface
// only when bind is 0.0.0.0 or ::, as a daemon that runs as a pod binds. The caller owns its
// lifecycle (ListenAndServe, Shutdown).
//
// Three audiences, three kinds of route: the state, which the operator, a registered session and
// Dispatch's read-only bearer read (stateReader); the claim lifecycle an agent's plugin drives
// (register, ready, exit), authenticated by its pane's boot token and then by the secret its
// registration was issued; and the operator's spawn surface, authenticated by the operator bearer.
func NewServer(bind string, port int, opts Options) *http.Server {
	serving := opts.Serving
	if serving == nil {
		serving = func(recorded ghrepo.Repository) ghrepo.Repository { return recorded }
	}
	if opts.Deployment.Roles == nil {
		opts.Deployment.Roles = plan.BuiltinRoles()
	}
	roles := pods.ClaimRolesOf(opts.Deployment)
	served := opts.Served
	if served == nil {
		served = func(ghrepo.Repository) bool { return false }
	}
	workingCopyArg := opts.WorkingCopyArg
	if workingCopyArg == nil {
		workingCopyArg = func(record.Issue, string) string { return `"$LEGION_WORKSPACE"` }
	}
	s := &server{
		state:                    opts.State,
		stateTransactions:        opts.StateTransactions,
		stateBound:               opts.StateReadBound,
		consumerLag:              opts.ConsumerLag,
		giveUps:                  opts.Intake,
		callerPod:                opts.CallerPod,
		supervisor:               opts.Supervisor,
		awaitStream:              opts.AwaitStream,
		streamPoint:              opts.StreamPoint,
		podUpdateRounds:          opts.PodUpdateRounds,
		requestPodUpdate:         opts.RequestPodUpdate,
		bootTokens:               opts.BootTokens,
		project:                  opts.Project,
		dispatchProject:          opts.DispatchProject,
		controller:               opts.Controller,
		steps:                    opts.Steps,
		deployment:               opts.Deployment,
		controllerRepository:     opts.ControllerRepository,
		controllerSkills:         opts.ControllerSkills,
		controllerLaunched:       opts.ControllerLaunched,
		pluginRelaunchable:       opts.PluginRelaunchable,
		noPluginInstall:          opts.NoPluginInstall,
		backend:                  opts.Backend,
		tokens:                   opts.Tokens,
		served:                   served,
		renames:                  opts.RepositoryRenames,
		serving:                  serving,
		repositoryVisibilityRead: opts.RepositoryVisibility,
		githubAPI:                opts.GitHubAPI,
		releaser:                 opts.Releaser,
		trees:                    opts.Trees,
		experiments:              opts.Experiments,
		source:                   opts.ExperimentSource,
		now:                      opts.Now,
		grants:                   opts.Grants,
		pool:                     opts.Pool,
		handlers:                 opts.Handlers,
		prepare:                  opts.PrepareRepository,
		unread:                   opts.RepositoryUnread,
		await:                    opts.AwaitRecovery,
		records:                  opts.Record,
		dispatch:                 opts.Dispatch,
		claimReady:               opts.ClaimReady,
		handoffCompleted:         opts.HandoffCompleted,
		confirmReportedMerge:     opts.ConfirmReportedMerge,
		workingCopyArg:           workingCopyArg,
		promptAgents:             opts.PromptAgents,
		capabilityReported:       opts.CapabilityReported,
		roleHoldersChanged:       opts.RoleHoldersChanged,
		releaseRecordStore:       opts.ReleaseRecords,
		claimActivity:            opts.ClaimActivity,
		gateRead:                 opts.GateRegistrationRead,
		signOffWritten:           opts.AfterSignOffStatusWrite,
		statusWriteRead:          opts.StatusWriteRead,
		acceptanceRetryWait:      cmp.Or(opts.AcceptanceRetryWait, time.Second),
		acceptance:               opts.Acceptance,
		completions:              opts.Completions,
		issueLocks:               cmp.Or(opts.IssueLocks, &issuelock.Locks{}),
		pause:                    opts.Pause,
		p0BoundConfigured:        opts.P0BoundConfigured,
		podReleases:              opts.PodReleases,
		issuePods:                opts.IssuePods,
		readiness:                opts.Ready,
		log:                      opts.Log,
		stopping:                 opts.Stopping,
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
	if s.now == nil {
		s.now = time.Now
	}
	if s.records == nil {
		s.records = record.NewStore()
	}
	if s.grants == nil {
		s.grants = credential.New(nil)
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.stopping == nil {
		s.stopping = context.Background()
	}
	s.stopping = pods.WithClaimRoles(s.stopping, roles)
	if s.drained == nil {
		s.drained = context.Background()
	}
	s.drained = pods.WithClaimRoles(s.drained, roles)
	if s.decisions == nil {
		s.decisions = NewRouteDecisions()
	}

	mux := http.NewServeMux()
	for _, route := range s.routes() {
		mux.HandleFunc(route.pattern, route.handler)
	}
	handler := trackTransactions(noteRequesters(mux))
	base := pods.WithClaimRoles(context.Background(), roles)
	return &http.Server{
		Addr:        net.JoinHostPort(bind, strconv.Itoa(port)),
		BaseContext: func(net.Listener) context.Context { return base },
		Handler: statingContract{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ctx := pods.WithClaimRoles(r.Context(), roles); ctx != r.Context() {
				r = r.WithContext(ctx)
			}
			handler.ServeHTTP(w, r)
		})},
		ReadHeaderTimeout: readHeaderTimeout,
	}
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
		{"POST /legion/v1/claims/wait", s.wait},
		{"POST /legion/v1/claims/wait-news", s.waitNews},
		{"POST /legion/v1/claims/release-records", s.releaseRecords},
		{"POST /legion/v1/repositories/visibility", s.repositoryVisibility},
		{"POST /legion/v1/grants", s.grant},
		{"POST /legion/v1/controller/secret", s.controllerSecret},
		{"POST /legion/v1/controller/github-credential", s.controllerGitHubCredential},
		{"POST /legion/v1/controller/notice", s.controllerNoticeRead},
		{"POST /legion/v1/handoff/complete", s.handoffComplete},
		{"POST /legion/v1/reviews/submit", s.submitReview},
		{"POST /legion/v1/issues/status", s.issueStatus},
		{"POST /legion/v1/issues/pod-update", s.issuePodUpdate},
		{"POST /legion/v1/claims/fresh-session", s.claimFreshSession},
		{"POST /legion/v1/claims/compact", s.claimCompact},
		{"POST /legion/v1/agents/stop", s.stopAgent},
		{"POST /legion/v1/agents/retry", s.retryAgent},
		{"POST /legion/v1/agents/suspend", s.suspendAgent},
		{"POST /legion/v1/agents/resume", s.resumeAgent},
		{"POST /legion/v1/gates/register", s.gateRegister},
		{"POST /legion/v1/plans/register", s.registerPlan},
		{"POST /legion/v1/tasks/stop", s.stopTask},
		{"POST /legion/v1/waves/release", s.waveRelease},
		{"POST /legion/v1/phase/backward", s.phaseBackward},
		{"POST /legion/v1/phase/retry", s.phaseRetry},
		{"POST /legion/v1/escalations", s.escalate},
		{"POST /legion/v1/stall/stopped", s.stallStopped},
		{"POST /legion/v1/signoff", s.signOff},
		{"POST /legion/v1/roots/close", s.closeRoot},
		{"POST /legion/v1/defects/report", s.reportDefect},
		{"POST /legion/v1/defects/withdraw", s.withdrawDefect},
		{"POST /legion/v1/children/park", s.removedChildRoute},
		{"POST /legion/v1/children/rerun", s.rerunChild},
		{"POST /legion/v1/reviews/assign", s.reviewAssign},
		{"POST /legion/v1/intake/replay", s.intakeReplay},
		{"POST /legion/v1/intake/discard", s.intakeDiscard},
		{"POST /legion/v1/project/pause", s.projectPause},
		{"POST /legion/v1/project/resume", s.projectResume},
		{"POST /legion/v1/project/p0-bound", s.projectP0Bound},
		{"POST /legion/v1/project/p0-bound/clear", s.projectP0BoundClear},
		{"POST /legion/v1/issues/pod-release-confirmation", s.issuePodReleaseConfirmation},
		{"GET /legion/v1/issues/pod-release-records", s.stateReader(s.podReleaseRecords)},

		{"POST /legion/v1/operator/claims", s.operator(s.spawn)},
		{"GET /legion/v1/operator/claims", s.operator(s.list)},
		{"POST /legion/v1/operator/claims/{token}/deliver", s.operator(s.claimRequest("deliver", s.deliverEvent, s.startedStatus))},
		{"POST /legion/v1/operator/claims/{token}/suspend", s.operator(s.claimRequest("suspend", suspendEvent, s.answeredStatus))},
		{"POST /legion/v1/operator/claims/{token}/resume", s.operator(s.claimRequest("resume", s.resumeEvent, s.startedStatus))},
		{"POST /legion/v1/operator/claims/{token}/stop", s.operator(s.claimRequest("stop", stopEvent, s.answeredStatus))},
		{"POST /legion/v1/operator/claims/{token}/retry", s.operator(s.retryClaim)},
		{"POST /legion/v1/operator/claims/{token}/compact", s.operator(s.compactClaim)},
		{"POST /legion/v1/operator/claims/{token}/forget-session", s.operator(s.forgetSession)},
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
		{"POST /legion/v1/operator/issues/pod-release-confirmation", s.operator(s.operatorIssuePodReleaseConfirmation)},
		{"GET /legion/v1/operator/issues/pod-release-records", s.operator(s.podReleaseRecords)},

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

// RouteDecisions is the claims whose decisions an API route is running now (server.decision).
// The daemon's stop keeps the worker stream connections of these claims open through the API's
// drain and closes every other one: a route's suspension or stop sends its process the shutdown
// frame over that connection.
type RouteDecisions struct {
	mu     sync.Mutex
	claims map[claim.Token]int
}

// NewRouteDecisions is a set no route has recorded a claim in yet.
func NewRouteDecisions() *RouteDecisions {
	return &RouteDecisions{claims: map[claim.Token]int{}}
}

// Holds is whether a route is running a decision of token's claim now.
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
	args = append(args, "error", err)
	if ended := r.Context().Err(); ended != nil && errors.Is(err, ended) {
		s.log.Warn(msg, args...)
		return
	}
	s.logFailure(msg, args...)
}

const recordNotFound = "RECORD_NOT_FOUND"

func (s *server) issueRecordRoute(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if storetext.Changes(key) {
		s.writeFailure(w, r, http.StatusNotFound, recordNotFound, "The daemon has no record for "+key)
		return
	}
	var caller *runtime.CallerPod
	if pod, inPod := s.podOfUnstatedCaller(r); inPod {
		caller = &pod
	}
	issue, recorded, claims, ok := s.recordState(w, r, key, caller, claim.Token(r.URL.Query().Get("claim")))
	if !ok {
		return
	}
	if !recorded {
		s.writeFailure(w, r, http.StatusNotFound, recordNotFound, "The daemon has no record for "+key)
		return
	}
	s.writeAnswerFrom(w, r, AnswerIssueRecord, http.StatusOK, issue, claims)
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

// Health is the body of `GET /healthz`: that the daemon answered, and the project it serves, so
// a caller that reached a daemon learns which project it reached rather than only that something
// is listening. The controller's boot check reads the project here, where it read
// `state.daemon.project` and paid for the whole state to learn one word.
type Health struct {
	Status  string `json:"status"`
	Project string `json:"project"`
}

func (s *server) healthRoute(w http.ResponseWriter, r *http.Request) {
	s.writeAnswer(w, r, AnswerHealth, http.StatusOK, Health{Status: "ok", Project: s.project})
}
