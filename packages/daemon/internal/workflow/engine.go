package workflow

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type Hook struct {
	Name   string
	On     string
	Moves  []string
	Every  int
	Roles  []claim.Role
	Prompt string
}

const HookEventWorkBack = "work_back"

type Config struct {
	Project              string
	Pods                 Pods
	IssueLocks           *issuelock.Locks
	Steps                []record.DesignStep
	Linger               time.Duration
	GoalCheckInterval    time.Duration
	TaskPluginFloor      int
	LaunchFailureLimit   int
	ProductionCheckRole  claim.Role
	DefaultSteps         []plan.Step
	Deployment           plan.Deployment
	Clock                func() time.Time
	ReviewAppLogin       string
	CommentReviews       bool
	Repositories         Repositories
	RepositoryRenames    ghrepo.Renames
	NoteUnread           func(key, resolved string)
	HearRepository       func(ctx context.Context, repo string)
	FollowIssue          func(key string)
	RereadIssue          func(key string)
	HoldCatchUp          func(id int64, issue string)
	MessageMarked        func(token claim.Token, mark time.Time)
	BootRelaunches       func(token claim.Token) bool
	PublishRoleHolders   func(ctx context.Context, tx pgx.Tx, issue string, nextAt time.Time) error
	Hooks                []Hook
	Experiments          []config.Experiment
	ExperimentSource     func(uint64) (uint64, error)
	StepAgent            func(ctx context.Context, tx pgx.Tx, agent claim.Token) StepAgent
	SlotRule             record.SlotRule
	ReadTotals           func(issue string, discover FactAgents) *FactTotals
	FinalWriteCovers     func(record.LaunchKey, time.Time) bool
	RecoverDeliveredEnds bool
	WorkspaceDir         WorkspaceDir
}

type Engine struct {
	store                 record.Store
	cfg                   Config
	log                   *slog.Logger
	bootSource, bootEvent string
	bootTaken             atomic.Bool
	deliveredEndsRead     atomic.Bool
	unprovedStarts        atomic.Int64
	coreEvents            CoreEvents
	nativeLinks           NativeLinks
}

var _ intake.Handler = (*Engine)(nil)

// taskSynchronize is true on every engine: S6 runs the task workflow everywhere, and the task import
// rollback that kept the old flow is gone (CoreDeletions f9cb6f34 and 7d3844d1 are now S6's own behaviour).
const taskSynchronize = true

func New(store record.Store, cfg Config, log *slog.Logger, core CoreDoor) *Engine {
	if cfg.GoalCheckInterval <= 0 {
		cfg.GoalCheckInterval = config.DefaultGoalCheckInterval
	}
	cfg.GoalCheckInterval = max(cfg.GoalCheckInterval, time.Microsecond)
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.ExperimentSource == nil {
		cfg.ExperimentSource = experiment.CryptoSource
	}
	if cfg.DefaultSteps == nil {
		cfg.DefaultSteps = config.Project{}.RunsByDefault()
	}
	if cfg.Deployment.Roles == nil {
		cfg.Deployment.Roles = plan.BuiltinRoles()
	}
	if log == nil {
		log = slog.Default()
	}
	cfg.SlotRule = cfg.SlotRule.OrMain()
	e := &Engine{store: store, cfg: cfg, log: log}
	e.coreEvents = core(store, e)
	return e
}

func (e *Engine) now() time.Time { return e.cfg.Clock().UTC() }

func (e *Engine) Now() time.Time { return e.now() }

func (e *Engine) SlotRule() record.SlotRule { return e.cfg.SlotRule }

func (e *Engine) ExperimentSource() func(uint64) (uint64, error) { return e.cfg.ExperimentSource }

func (e *Engine) RepositoryRenames() ghrepo.Renames { return e.cfg.RepositoryRenames }

func (e *Engine) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	return e.apply(ctx, tx, fact)
}

func (e *Engine) apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if issue, ok := fact.(intake.DispatchIssue); ok && e.usesNativeLinks(issue.Key) {
		if err := e.noteFactLinkDebt(ctx, tx, issue); err != nil {
			return intake.Result{}, err
		}
		issue.Links, issue.LinksKnown = nil, false
		fact = issue
	}
	if refusal, err := e.requestRefusal(ctx, tx, fact); err != nil || refusal != nil {
		return intake.Result{Refusal: refusal, Unspent: refusal != nil}, err
	}
	switch fact := fact.(type) {
	case intake.DispatchIssue:
		return e.dispatchIssue(ctx, tx, fact)
	case intake.GateRegistered:
		return e.gateRegistered(ctx, tx, fact)
	case intake.DispatchArtifact:
		return e.dispatchArtifact(ctx, tx, fact)
	case intake.GateAboveDispatch:
		return e.gateAboveDispatch(ctx, tx, fact)
	case intake.PendingBasisRead:
		return e.pendingBasisRead(ctx, tx, fact)
	case intake.BasisChangesRead:
		return e.basisChangesRead(ctx, tx, fact)
	case intake.ReparentRead:
		return e.reparentRead(ctx, tx, fact)
	case intake.GateRequestFound:
		return e.gateRequestFound(ctx, tx, fact)
	case intake.CatchUpApplied:
		return e.catchUpApplied(ctx, tx, fact)
	case intake.DispatchAskOpened:
		return e.dispatchAskOpened(ctx, tx, fact)
	case intake.DispatchAskClosed:
		return e.dispatchAskClosed(ctx, tx, fact)
	case intake.DispatchAskReply:
		return e.dispatchAskReply(ctx, tx, fact)
	case intake.DispatchApprovalMoved:
		return e.dispatchApprovalMoved(ctx, tx, fact)
	case intake.DispatchAskRestored:
		return e.dispatchAskRestored(ctx, tx, fact)
	case intake.DispatchCheckState:
		return intake.Result{}, nil
	case intake.DefectReport:
		return e.defectReport(ctx, tx, fact)
	case intake.DefectWithdrawal:
		return e.defectWithdrawal(ctx, tx, fact)
	case intake.ClaimLaunched:
		if fact.Issue == "" {
			return intake.Result{}, nil
		}
		if err := e.store.KeepLaunch(ctx, tx, record.LaunchKey{Claim: fact.Claim, Generation: fact.Generation}, fact.Profile); err != nil {
			return intake.Result{}, err
		}
		issue, err := e.store.Issue(ctx, tx, fact.Issue)
		if err != nil || issue == nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.splitAtProfile(ctx, tx, *issue, fact.Claim, fact.Generation)
	case intake.ClaimReady:
		return e.claimReady(ctx, tx, fact)
	case intake.ClaimFailed:
		return e.claimFailed(ctx, tx, fact)
	case intake.ChildArchitectStopped:
		return e.childArchitectStopped(ctx, tx, fact)
	case intake.SessionLost:
		return e.sessionLost(ctx, tx, fact)
	case intake.SessionStoreFault:
		return e.sessionStoreFault(ctx, tx, fact)
	case intake.ClaimWriteRefused:
		return e.claimWriteRefused(ctx, tx, fact)
	case intake.MemoryGuardKill:
		return e.memoryGuardKill(ctx, tx, fact)
	case intake.ControllerMemoryGuardKill:
		return e.controllerMemoryGuardKill(ctx, fact)
	case intake.RestartPhase:
		return e.restartPhase(ctx, tx, fact)
	case intake.BackwardMove:
		return e.backward(ctx, tx, fact)
	case intake.SignOff:
		return e.signOff(ctx, tx, fact)
	case intake.CloseRoot:
		return e.closeRoot(ctx, tx, fact)
	case intake.TaskStopped:
		return e.taskStopped(ctx, tx, fact)
	case intake.LingerExpired:
		return e.lingerExpired(ctx, tx, fact)
	case intake.StopReached:
		return e.stopReached(ctx, tx, fact)
	case intake.DaemonBooted:
		return e.booted(ctx, tx, fact)
	case intake.ProjectResumed:
		return e.projectResumed(ctx, tx, fact)
	case intake.OwnersAcceptanceRepair:
		return intake.Result{}, e.ownersAcceptanceRepair(ctx, tx)
	case intake.CheckReport:
		return e.checkReported(ctx, tx, fact)
	case intake.CheckLookEnded:
		return e.checkLookEnded(ctx, tx, fact)
	case intake.CheckWakeDue:
		return e.checkWakeDue(ctx, tx, fact)
	case intake.CheckWakeRescheduled:
		return e.checkWakeRescheduled(ctx, tx, fact)
	case intake.CheckBound:
		return e.checkBound(ctx, tx, fact)
	case intake.DispatchResultChanged:
		if !fact.DirectVerification || !fact.RecordsOwnCheck() || fact.ResultID == "" {
			return intake.Result{}, nil
		}
		return intake.Result{}, e.readDeliveryChecks(ctx, tx, fact.Key, record.OutstandingDeliveryCheckRead{Result: fact.ResultID})
	case intake.DispatchPullRequestFinalized:
		return intake.Result{}, e.readDeliveryChecks(ctx, tx, fact.Key, record.OutstandingDeliveryCheckRead{
			Repository: fact.Repository, PullRequest: fact.PullRequest, MergeCommit: fact.MergeCommit, OnlyWithResult: true,
		})
	case intake.RetroReport:
		return e.retroReported(ctx, tx, fact)
	case intake.ListenerWake:
		return e.listenerWake(ctx, tx, fact)
	case intake.WaitDeclared:
		return e.waitDeclared(ctx, tx, fact)
	case intake.WaitNews:
		return e.waitNews(ctx, tx, fact)
	case intake.WaitDue:
		return e.waitDue(ctx, tx, fact)
	case intake.GoalCheckDue:
		return e.goalCheckDue(ctx, tx, fact)
	case intake.VolumeNearFull:
		return e.volumeNearFull(ctx, tx, fact)
	case intake.OlderPluginTask:
		return e.olderPluginTask(ctx, tx, fact)
	case intake.ChildAdoption, intake.ControllerTick, intake.DispatchClaim, intake.DispatchConsumerPosition, intake.DispatchReport,
		intake.ForeignIssue, intake.HandoffComplete, intake.Handover, intake.KeptNotice, intake.LingerDeadline, intake.OwedPass,
		intake.P0BoundChanged, intake.ProjectUpdated, intake.RankDecisionRead, intake.RankExpired, intake.RankOrder,
		intake.SignalDeadline, intake.TaskConfirmed, intake.TreeLeave:
		return intake.Result{}, nil
	default:
		return intake.Result{Unnamed: true}, nil
	}
}

func (e *Engine) readDeliveryChecks(ctx context.Context, tx pgx.Tx, key string, request record.OutstandingDeliveryCheckRead) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Project != e.cfg.Project || record.OutOfWorkflow(issue.Status) {
		return err
	}
	if request.OnlyWithResult {
		return record.EnqueueFinalizedDeliveryCheckRead(ctx, tx, e.store, key, request, e.now())
	}
	return e.enqueue(ctx, tx, key, request)
}

var binaryUnits = []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
