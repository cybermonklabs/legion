package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"k8s.io/client-go/kubernetes"

	legionclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type overrides struct {
	runtime                 runtimeFactory
	clock                   supervise.Clock
	podStartClock           supervise.Clock
	noWakeJitter            bool
	wakePaceClock           supervise.Clock
	getenv                  func(string) string
	environ                 []string
	orphanSweep             time.Duration
	outboxSweep             time.Duration
	outboxNow               func() time.Time
	podLoadSettle           time.Duration
	releaseTiming           projectReleaseTiming
	controllerRetry         time.Duration
	claimIndexRetry         func(attempt int) time.Duration
	stopBudget              time.Duration
	controllerFirstWake     time.Duration
	controllerTicks         <-chan time.Time
	keeperTicks             <-chan time.Time
	idleTick                time.Duration
	catchUpRetry            time.Duration
	catchUpRootTimeout      time.Duration
	catchUpAttemptBound     time.Duration
	admissionReconcileBound time.Duration
	bootTimeout             time.Duration
	bootCall                time.Duration
	bootClaimClock          legionclock.Clock
	bootCallBegan           func(call string, began, deadline time.Time)
	appCalls                *appCallBounds
	refreshClock            legionclock.Clock
	owedRest                time.Duration
	retainedRelistAfter     time.Duration
	readRetry               *bootprobe.Retry
	owedPasses              func(*owedPassTimer)
	gate                    func(ctx context.Context) error
	probe                   func(ctx context.Context, rt runtime.Runtime) (bootprobe.ImageReport, error)
	storeOpenRetry          *bootprobe.Retry
	clusterCheckBound       time.Duration
	storeOpenBound          time.Duration

	rateEventsFirstTick <-chan time.Time

	storeTracer             pgx.QueryTracer
	projectLockWait         *bootprobe.Retry
	projectLockCheck        time.Duration
	projectLockClock        legionclock.Clock
	exitProcess             func(code int, holder string)
	holdStep                func(step string)
	workflowTokens          appauth.Source
	githubAPI               string
	listen                  func(network, address string) (net.Listener, error)
	release                 string
	stopBegan               func()
	paneLegion              string
	paneUser                *paneUserHost
	streamListen            func(network, address string) (net.Listener, error)
	quotaListen             func(network, address string) (net.Listener, error)
	fleetAlerts             func(*fleetalert.Writer)
	beforeServingLatched    func(ctx context.Context)
	pluginRelaunchable      *bool
	checkLaunch             func(context.Context, supervise.Claim) error
	holdOutbox              func(record.OutboxRow) bool
	outboxLaneCount         func(int)
	beforeStartTask         func(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest)
	passedStartStop         func(ctx context.Context, row record.OutboxRow)
	beforeStartRecord       func(ctx context.Context, row record.OutboxRow)
	beforeStartCut          func(ctx context.Context, request supervise.RequestEnd)
	beforeProcessStart      func(ctx context.Context, c supervise.Claim)
	beforeTaskSnapshot      func(context.Context, string)
	taskQueue               func(*taskIssueQueue)
	beforeOutboxStatusWrite func(record.OutboxRow)
	dropConsumedEvent       func(intake.Fact) bool
	failOutboxFinish        func(record.OutboxRow) error
	supervising             func(sup *supervisor, apply func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error))
	workflowRecords         func(record.Store)
	bootSupervisor          func(*supervisor)
	bootAgentRuns           func(*taskwayRuns)
	keepOverMachines        bool
	streamWaitBegan         func(claim.Token)
	beforeDecision          func(claim.Token, supervise.Event)
	experimentSource        func(uint64) (uint64, error)
	totalsRead              func(agents []claim.Token, reads workflow.FactReads)
	modelTotalsJoined       func(claim.Token)
	totalsClock             supervise.Clock
	beforeKeepFinal         func(stream.FinalTotals)
	finalsWaitBegan         func(agents []claim.Token)
	taskConfirmedApplied    func(token claim.Token, delivery string, err error)
	beforeAdmissionMove     func(ctx context.Context, issue, operation string) error
	holdCatchUp             func(ctx context.Context)
	launchMarkRefused       func(refused func(ctx context.Context, target runtime.GatewayClassTarget))
	editSandboxOptions      func(*sandbox.Options)
	// actorSubstrate, when set, is the actor runtime's Agent Substrate client in place of the dial of
	// runtime.actors.api_address; the factory builds the rest of the runtime as it does for a dial.
	actorSubstrate substrate.Client
}

type plan struct {
	identityAs              func(ctx context.Context, app appauth.AppRole, role claim.Role, repository ghrepo.Repository) (runtime.GitIdentity, error)
	knownIdentity           func(app appauth.AppRole) (runtime.GitIdentity, bool)
	repository              func(ctx context.Context, issue string) (ghrepo.Repository, string, error)
	launchRepository        func(ctx context.Context, issue string) (launchRepository, error)
	currentRepository       func(ctx context.Context, repo ghrepo.Repository) ghrepo.Repository
	recordedRepository      func(ctx context.Context, issue string) (string, error)
	ensureWorkspace         func(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error
	provisionTask           func(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string, task runtime.TaskWorktree) (string, error)
	prepareReview           func(ctx context.Context, issue string, repo ghrepo.Repository, git, base, head string) error
	roleFile                func(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (prompts.RepositoryRole, error)
	controllerRoleFile      func(ctx context.Context) (prompts.RepositoryRole, error)
	repositoryRoles         func(ctx context.Context, repo ghrepo.Repository, branch string) ([]stepplan.PlanRole, error)
	controllerRepository    func(ctx context.Context) (api.ControllerRepository, error)
	controllerSkills        func() []api.RepositorySkillFile
	owner                   func(ctx context.Context, project string, c supervise.Claim) (claim.Token, error)
	repositories            *repositories
	installed               *appauth.Installed
	left                    *appauth.LeftOut
	launchReads             *appauth.LaunchReads
	stepStands              func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error)
	recordStartFailure      func(context.Context, claim.Token, supervise.StartObligation, uint64, string) (bool, error)
	waitHolds               func(context.Context, supervise.Claim, supervise.Delivery) (bool, error)
	waitTaskCurrent         func(context.Context, supervise.Claim, string) (bool, error)
	lookHolds               func(ctx context.Context, issue string, role claim.Role, look supervise.CheckLook, lookID string) (bool, error)
	retroWakeHolds          func(ctx context.Context, issue string) (bool, error)
	retroAfterCloseHolds    func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error)
	rootHears               func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error)
	rootTask                func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, []byte, error)
	designNews              func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error)
	agentProgramOf          func(claim.Role) string
	taskText                func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error)
	reportTaskText          func(context.Context, supervise.Claim, supervise.Delivery) string
	retireBoundReports      func(context.Context, supervise.Claim) (supervise.ReportRetirement, error)
	readReportRetryStart    func(context.Context, supervise.Claim) (supervise.StartWork, error)
	workingCopy             func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error)
	treeClosable            func(ctx context.Context, c supervise.Claim) (bool, error)
	phaseRole               func(ctx context.Context, issue string) (claim.Role, error)
	waitsOnChildren         func(ctx context.Context, c supervise.Claim) (bool, error)
	exitAwaits              func(ctx context.Context, c supervise.Claim) (bool, error)
	cacheRepositories       func() []ghrepo.Repository
	memoryGuardKills        *memoryGuardKills
	podFailures             *podFailures
	agentRuns               *taskwayRuns
	taskEnds                *taskEnds
	ownJobPods              *ownJobPods
	agentRegistry           *taskway.Registry
	setAgentRuns            func(*taskwayRuns)
	volumeReports           *volumeTrimReports
	launchRounds            *launchRounds
	launchMarks             *launchMarks
	actorOperators          *actorOperators // the operator route's admission under runtime actors; nil serves no route
	pauseFlag               *pauseFlag
	taskConfirmed           func(context.Context, supervise.Claim)
	taskStartDue            func(supervise.Claim, func())
	launchStarted           func(c supervise.Claim) bool
	workerEvent             func(context.Context, workerevent.Event) error
	workerEventsWith        func(context.Context, []workerevent.Event, func(context.Context) error) error
	workerPrompt            func(context.Context, workerevent.Event, supervise.Delivery, string) error
	workerRelease           string
	sessionLost             func(c supervise.Claim, cause supervise.SessionLoss, detail string)
	sessionStoreFault       func(c supervise.Claim, detail string)
	providerErrorRunReached func(c supervise.Claim, reason string)
	roleFailed              func(supervise.RoleFailure)
	claimWriteRefused       func(supervise.WriteRefusal)
	tools                   map[string]string
	project                 string
	operatorToken           string
	stateToken              string
	secrets                 map[string]string
	listener                listenerCredential
	roleService             *notify.RoleServiceClient
	nats                    natsConnection
	callerRecords           kubernetes.Interface
	instructions            string
	instructionsCopies      *instructionsCopies
	planGuidance            string
	hookPrompts             map[string]string
	prompts                 *prompts.Composer
	commandPrompts          *prompts.Composer
	roleReferences          promptrefs.Names
	stream                  string
	newRuntime              runtimeFactory
	gate                    func(ctx context.Context) error
	launchGate              func(ctx context.Context) error
	probe                   func(ctx context.Context, rt runtime.Runtime) (bootprobe.ImageReport, error)
	clusterCheck            func(ctx context.Context) error
	claimsCheck             func(ctx context.Context, st *store.Store) error
	modelFallback           func(ctx context.Context) string
	clock                   supervise.Clock
	podStartClock           supervise.Clock
	orphanSweep             time.Duration
	bootCall                time.Duration
	bootClaimClock          legionclock.Clock
	bootCallBegan           func(call string, began, deadline time.Time)
	podLoadSettle           time.Duration
	releaseTiming           projectReleaseTiming
	controllerRetry         time.Duration
	keeperTicks             <-chan time.Time
	claimIndexRetry         func(attempt int) time.Duration
	stopBudget              time.Duration
	stopBegan               func()
	secretsEnroller         supervise.Enroller
	secretsRegistrar        supervise.Registrar
	pluginRelaunchable      bool
	plugins                 *runtime.PluginInstall
	pluginsSource           string
	secretsLogin            *cipher.Client
	beforeServingLatched    func(ctx context.Context)
	checkLaunch             func(context.Context, supervise.Claim) error
	checkProcessStart       func(context.Context, supervise.Claim) error
	podTriesStopped         func(context.Context, supervise.Claim) error
	orderProcessStart       runtime.OrderProcessStart
	codexIssues             *codexIssuePolicy
	release                 *projectRelease
	enqueue                 func(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error)
	holdOutbox              func(record.OutboxRow) bool
	outboxLaneCount         func(int)
	beforeStartTask         func(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest)
	passedStartStop         func(ctx context.Context, row record.OutboxRow)
	beforeStartRecord       func(ctx context.Context, row record.OutboxRow)
	beforeStartCut          func(ctx context.Context, request supervise.RequestEnd)
	beforeProcessStart      func(ctx context.Context, c supervise.Claim)
	beforeOutboxStatusWrite func(record.OutboxRow)
	dropConsumedEvent       func(intake.Fact) bool
	failOutboxFinish        func(record.OutboxRow) error
	streamWaitBegan         func(claim.Token)
	beforeDecision          func(claim.Token, supervise.Event)
	streamListen            func(network, address string) (net.Listener, error)
	fleetAlerts             func(*fleetalert.Writer)
	totalsClock             supervise.Clock
	beforeKeepFinal         func(stream.FinalTotals)
	paneModes               paneuser.Modes
	paneActs                paneActs
	projectHold             *projectHold
}

func prepare(cfg config.Config, log *slog.Logger, o overrides) (*plan, error) {
	getenv := o.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	hostOMP := o.runtime == nil
	host := thisHost()
	if o.paneUser != nil {
		host = *o.paneUser
	}
	reads, err := readBoot(cfg, o.environment(), getenv, hostOMP, host, o.paneLegion, log)
	if err != nil {
		return nil, err
	}
	warnWhatEveryPaneReaches(cfg, reads, log)
	paneModes := reads.tmux.pane.Modes()
	if err := paneuser.PrepareStateDir(cfg.StateDir, paneModes, tmux.StateDirLayout(cfg.StateDir), log); err != nil {
		return nil, fmt.Errorf("create state directory %s: %w", cfg.StateDir, err)
	}
	composer, err := prompts.NewFor(cfg.StateDir, prompts.Options{Review: promptReview(cfg)})
	if err != nil {
		return nil, fmt.Errorf("construct role prompts: %w", err)
	}
	var commandComposer *prompts.Composer
	if len(cfg.ACPRoles) > 0 {
		commandComposer, err = prompts.NewFor(cfg.StateDir, prompts.Options{Review: promptReview(cfg), TaskByCommand: true})
		if err != nil {
			return nil, fmt.Errorf("construct role prompts for tasks by command: %w", err)
		}
	}

	copies, instructions, planGuidance, err := writeInstructionsCopies(cfg, reads, log)
	if err != nil {
		return nil, err
	}

	clock := o.clock
	if clock == nil {
		clock = supervise.RealClock{}
	}
	podStartClock := o.podStartClock
	if podStartClock == nil {
		podStartClock = clock
	}
	totalsClock := o.totalsClock
	if totalsClock == nil {
		totalsClock = clock
	}
	orphanSweep := o.orphanSweep
	if orphanSweep == 0 {
		orphanSweep = orphanSweepInterval
	}
	controllerRetry := o.controllerRetry
	if controllerRetry == 0 {
		controllerRetry = controllerRetryFirst
	}
	claimIndexRetry := o.claimIndexRetry
	if claimIndexRetry == nil {
		claimIndexRetry = claimIndexPause
	}
	stop := o.stopBudget
	if stop == 0 {
		stop = stopBudget
	}
	secretsEnroller, secretsRegistrar, secretsLogin := newSecretsLogin(cfg, log)
	plugins, pluginsSource := ResolvedPlugins(cfg)
	pluginRelaunchable := cfg.Runtime.Name == "tmux" || plugins != nil
	if o.pluginRelaunchable != nil {
		pluginRelaunchable = *o.pluginRelaunchable
	}
	p := &plan{
		repositories: newRepositories(cfg.Project, cfg.RepositoryRenames), installed: appauth.NewInstalled(), left: appauth.NewLeftOut(),
		launchReads: appauth.NewLaunchReads(clock.Now, log),
		project:     reads.project, operatorToken: reads.operatorToken, stateToken: reads.stateToken, secrets: reads.secrets, nats: reads.nats, callerRecords: reads.callerRecords, instructions: instructions, instructionsCopies: copies, planGuidance: planGuidance,
		hookPrompts: reads.hookPrompts, prompts: composer, roleReferences: prompts.RoleReferences(),
		commandPrompts: commandComposer,
		tools:          reads.tmux.tools, clock: clock, podStartClock: podStartClock, orphanSweep: orphanSweep, podLoadSettle: o.podLoadSettle, controllerRetry: controllerRetry, keeperTicks: o.keeperTicks, claimIndexRetry: claimIndexRetry, stopBudget: stop, stopBegan: o.stopBegan,
		bootCall: o.bootCall, bootClaimClock: o.bootClaimClock, bootCallBegan: o.bootCallBegan,
		releaseTiming:   o.releaseTiming,
		secretsEnroller: secretsEnroller, secretsRegistrar: secretsRegistrar, secretsLogin: secretsLogin,
		beforeServingLatched: o.beforeServingLatched,
		pluginRelaunchable:   pluginRelaunchable, plugins: plugins, pluginsSource: pluginsSource, checkLaunch: o.checkLaunch,
		release:  &projectRelease{},
		taskEnds: &taskEnds{}, ownJobPods: &ownJobPods{},
		holdOutbox: o.holdOutbox, beforeStartTask: o.beforeStartTask, passedStartStop: o.passedStartStop, dropConsumedEvent: o.dropConsumedEvent,
		beforeStartRecord:       o.beforeStartRecord,
		beforeStartCut:          o.beforeStartCut,
		beforeProcessStart:      o.beforeProcessStart,
		outboxLaneCount:         o.outboxLaneCount,
		beforeOutboxStatusWrite: o.beforeOutboxStatusWrite, failOutboxFinish: o.failOutboxFinish,
		streamWaitBegan: o.streamWaitBegan, beforeDecision: o.beforeDecision, streamListen: o.streamListen,
		fleetAlerts: o.fleetAlerts,
		totalsClock: totalsClock, beforeKeepFinal: o.beforeKeepFinal, paneModes: paneModes,
	}
	switch cfg.Runtime.Name {
	case "kubernetes":
		p.paneActs = ownActs{}
		err = prepareSandbox(cfg, o, reads.sandbox, p)
	case config.RuntimeActors:
		p.paneActs = ownActs{}
		prepareActors(cfg, o, reads.actors, log, p)
	default:
		err = prepareTmux(cfg, log, o, reads.paneDispatchToken, reads.tmux, p)
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

func warnWhatEveryPaneReaches(cfg config.Config, reads bootReads, log *slog.Logger) {
	if !cfg.Runtime.RunsLaunchers() && reads.tmux.pane == nil {
		log.Warn("legion daemon: every pane runs as this daemon's own Unix user, so an agent can read every key the daemon reads: its database URL (postgres_dsn, or LEGION_POSTGRES_DSN), its database password file, its own NATS credential and its operator token. Give the panes a Unix user of their own with runtime.tmux.pane_user")
	}
	if reads.nats.credential.Source() == natsauth.SourcePaneSeed {
		log.Warn("legion daemon: this daemon connects to NATS with the pane seed every agent it launches is handed, so every agent holds the daemon's own NATS identity. Give the daemon a credential of its own with nats_daemon_nkey_seed_file or nats_daemon_service_token_file")
	}
}
