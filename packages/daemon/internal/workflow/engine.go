// Package workflow applies the daemon-owned phase transition table inside intake's transaction.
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
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Hook is one hook of the deployment as the engine runs it: its words are the text, never a
// path. The configuration holds the same hook with the path a deployment may have written
// instead (config.Hook), and boot reads that file, so nothing here opens one.
type Hook struct {
	Name   string
	On     string
	Moves  []string
	Every  int
	Roles  []claim.Role
	Prompt string
}

// HookEventWorkBack is the one event a hook of this engine stands on: an issue's work went back
// a phase, which the daemon counts by the move's own `<from>-<to>` pair (phase.MovePairs).
// It is the word the configuration spells as well (config.HookEventWorkBack), written out again
// here because this package imports no configuration: a hook reaches the engine with its event
// as the operator wrote it, and recordPass fires the hooks that name this one.
const HookEventWorkBack = "work_back"

// Config supplies the project-scoped workflow limits and the clock used only to stamp durable
// outbox deadlines. Zero limits take their shipped defaults.
type Config struct {
	Project              string
	Pods                 Pods
	IssueLocks           *issuelock.Locks
	Steps                []record.DesignStep
	Linger               time.Duration
	WorkerSilence        time.Duration
	LaunchFailureLimit   int
	ProductionCheckBound time.Duration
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
	LinksTaken           func(ctx context.Context, issue string, links []record.PullRequestLink)
	FollowIssue          func(key string)
	ReadMergeState       func(pr PullRequestKey)
	ResolveReview        func(ctx context.Context, review intake.PullRequestReview) (intake.PullRequestReview, error)
	ReadBaseMergeStates  func(repo, base string, reads []BaseRead)
	BasePushed           func(repo, branch, before, after string)
	HoldCatchUp          func(id int64, issue string)
	MessageMarked        func(token claim.Token, mark time.Time)
	PublishRoleHolders   func(ctx context.Context, tx pgx.Tx, issue string, nextAt time.Time) error
	Hooks                []Hook
	Experiments          []config.Experiment
	ExperimentSource     func(uint64) (uint64, error)
	StepAgent            func(ctx context.Context, tx pgx.Tx, agent claim.Token) StepAgent
	SlotRule             record.SlotRule
	ReadTotals           func(ctx context.Context, agents []claim.Token) (FactReads, FactPendingFinals)
	WorkspaceDir         WorkspaceDir
}

// Engine interprets the table of each issue's walk (Walk: Table, or the table of its plan's line)
// and writes only records and outbox rows through the supplied Store.
type Engine struct {
	store                 record.Store
	cfg                   Config
	log                   *slog.Logger
	claimRoles            []claim.Role
	droppedSettlements    *intake.RecentKeys[intake.SettlementIdentity]
	bootSource, bootEvent string
	bootTaken             atomic.Bool
	unprovedStarts        atomic.Int64
	coreEvents            CoreEvents
}

var _ intake.Handler = (*Engine)(nil)

// New constructs a workflow engine, taking the shipped production check bound, default steps,
// deployment and clock for every one of them a caller omits, and the daemon's own slot rule
// (record.MainRule) where it names none. A deployment it takes is a fresh map of Legion's own roles
// for each engine, so a role one engine adds reaches no other. The engine settles its issues
// through the workflow core core builds over it (CoreDoor).
func New(store record.Store, cfg Config, log *slog.Logger, core CoreDoor) *Engine {
	if cfg.ProductionCheckBound <= 0 {
		cfg.ProductionCheckBound = 336 * time.Hour
	}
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
	e := &Engine{store: store, cfg: cfg, log: log, claimRoles: pods.ClaimRolesOf(cfg.Deployment),
		droppedSettlements: intake.NewRecentKeys[intake.SettlementIdentity](intake.DroppedSettlementsKept)}
	e.coreEvents = core(store, e)
	return e
}

func (e *Engine) now() time.Time { return e.cfg.Clock().UTC() }

// Now is the engine's clock, which a runner built over the engine reads (corerun.Clock), so the
// times the workflow core writes are the engine's.
func (e *Engine) Now() time.Time { return e.now() }

// SlotRule is the slot rule this engine runs (Config.SlotRule, the daemon's own where its caller
// named none): the rule the admission pass that shares the engine judges by too, so the slot mark
// of each start and the pass's judgement read one rule.
func (e *Engine) SlotRule() record.SlotRule { return e.cfg.SlotRule }

// ExperimentSource is the random source every `random` experiment is drawn with
// (Config.ExperimentSource): this engine's draw of each child it records, and admission's of each
// tree and issue it records, which reads it here rather than holding a second one.
func (e *Engine) ExperimentSource() func(uint64) (uint64, error) { return e.cfg.ExperimentSource }

// RepositoryRenames is the deployment's repository equivalence (Config.RepositoryRenames), which
// admission hands the reads of the record it makes outside the engine (PhaseFinished,
// PhaseWorkerOwedTurn), so a link and the row it names under the two names of a configured pair
// are one pull request there as they are here.
func (e *Engine) RepositoryRenames() ghrepo.Renames { return e.cfg.RepositoryRenames }

// Deployment is the roles a step may name as this engine holds them (Config.Deployment, Legion's
// own where its Config set none): the deployment the engine judges a lost role by (lostRole). The
// daemon's outbox takes it from the running engine to judge each queued merge-forward message
// (MergeForwardAt), whichever daemon wrote the row.
func (e *Engine) Deployment() plan.Deployment { return e.cfg.Deployment }

// Apply changes workflow-owned phase state for one durable intake fact. It never performs I/O;
// every externally visible consequence is an outbox row committed with the record change.
//
// After applying a fact, askMergeState schedules a read if the round needs one. A refused
// fact asks for no read. The central switch keeps an early return from a handler from
// silently stopping the ladder.
func (e *Engine) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	result, err := e.apply(ctx, tx, fact)
	if err != nil || result.Refusal != nil {
		return result, err
	}
	return result, e.askMergeState(ctx, tx, fact)
}

func (e *Engine) apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if refusal, err := e.requestRefusal(ctx, tx, fact); err != nil || refusal != nil {
		return intake.Result{Refusal: refusal, Unspent: refusal != nil}, err
	}
	if refusal, err := e.sinksHeldCall(ctx, tx, fact); err != nil || refusal != nil {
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
		return e.checkState(ctx, tx, fact)
	case intake.DefectReport:
		return e.defectReport(ctx, tx, fact)
	case intake.DefectWithdrawal:
		return e.defectWithdrawal(ctx, tx, fact)
	case intake.PullRequestOpened:
		return e.pullRequestOpened(ctx, tx, fact)
	case intake.PullRequestSynchronized:
		return e.pullRequestSynchronized(ctx, tx, fact)
	case intake.Push:
		result, err := e.push(ctx, tx, fact)
		if err != nil {
			return result, err
		}
		_, err = e.basePush(ctx, tx, intake.BasePush{Repo: fact.Repo, Branch: fact.Branch, Before: fact.Before, After: fact.After})
		return result, err
	case intake.BasePush:
		return e.basePush(ctx, tx, fact)
	case intake.PullRequestChecks:
		woken, err := e.wakeOnSettlement(ctx, tx, fact)
		if err != nil {
			return intake.Result{}, err
		}
		return e.checks(ctx, tx, fact, woken)
	case intake.PullRequestMergeability:
		return e.mergeability(ctx, tx, fact)
	case intake.PullRequestReview:
		return e.review(ctx, tx, fact)
	case intake.PullRequestMerged:
		return e.merged(ctx, tx, fact)
	case intake.PullRequestLinkReadDone:
		return e.pullRequestLinkRead(ctx, tx, fact)
	case intake.PullRequestClosed:
		return e.closed(ctx, tx, fact)
	case intake.PullRequestBranchReadDone:
		return e.pullRequestBranchRead(ctx, tx, fact)
	case intake.StackedCarryReadDone:
		return e.stackedCarryRead(ctx, tx, fact)
	case intake.PullRequestDequeued:
		return e.dequeued(ctx, tx, fact)
	case intake.PullRequestReviewRequests:
		return intake.Result{}, nil
	case intake.PullRequestDraft:
		return e.pullRequestDraft(ctx, tx, fact)
	case intake.PullRequestMergeStateUnread:
		return e.mergeStateUnread(ctx, tx, fact)
	case intake.MergeQueueReadDone:
		return e.mergeQueueReadDone(ctx, tx, fact)
	case intake.CloseChecksRead:
		return e.closeChecksRead(ctx, tx, fact)
	case intake.MergeRead:
		return e.mergeRead(ctx, tx, fact)
	case intake.MergeUnread:
		return e.mergeUnread(ctx, tx, fact)
	case intake.MergeSnapshotRead:
		return e.mergeSnapshotRead(ctx, tx, fact)
	case intake.DispatchResultChanged:
		return e.resultChanged(ctx, tx, fact)
	case intake.ConflictConfirmDone:
		return e.conflictConfirmDone(ctx, tx, fact)
	case intake.ForwardMergeComputed:
		return e.forwardMergeComputed(ctx, tx, fact)
	case intake.PullRequestMissing:
		return e.pullRequestMissing(ctx, tx, fact)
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
	case intake.SessionLost:
		return e.sessionLost(ctx, tx, fact)
	case intake.SessionStoreFault:
		return e.sessionStoreFault(ctx, tx, fact)
	case intake.ClaimWriteRefused:
		return e.claimWriteRefused(ctx, tx, fact)
	case intake.MemoryGuardKill:
		return e.memoryGuardKill(ctx, tx, fact)
	case intake.ControllerMemoryGuardKill:
		return e.controllerMemoryGuardKill(ctx, tx, fact)
	case intake.RetryOrEscalate:
		return e.retryOrEscalate(ctx, tx, fact)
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
	case intake.TaskJoined:
		return e.taskJoined(ctx, tx, fact)
	case intake.PlanGiven:
		return e.planGiven(ctx, tx, fact)
	case intake.LingerExpired:
		return e.lingerExpired(ctx, tx, fact)
	case intake.DaemonBooted:
		return e.booted(ctx, tx, fact)
	case intake.CutoverMergerRepair:
		return e.cutoverMergerRepair(ctx, tx, fact)
	case intake.OwnersAcceptanceRepair:
		return intake.Result{}, e.ownersAcceptanceRepair(ctx, tx)
	case intake.CheckReport:
		return e.checkReported(ctx, tx, fact)
	case intake.CheckLookEnded:
		return e.checkLookEnded(ctx, tx, fact)
	case intake.CheckWakeDue:
		return e.checkWakeDue(ctx, tx, fact)
	case intake.CheckBound:
		return e.checkBound(ctx, tx, fact)
	case intake.RetroReport:
		return e.retroReported(ctx, tx, fact)
	case intake.RetroBoundEnded:
		return e.retroBoundEnded(ctx, tx, fact)
	case intake.ListenerWake:
		return e.listenerWake(ctx, tx, fact)
	case intake.WaitDeclared:
		return e.waitDeclared(ctx, tx, fact)
	case intake.WaitNews:
		return e.waitNews(ctx, tx, fact)
	case intake.WaitDue:
		return e.waitDue(ctx, tx, fact)
	case intake.PodBackstopDue:
		return e.podBackstopDue(ctx, tx, fact)
	case intake.VolumeNearFull:
		return e.volumeNearFull(ctx, tx, fact)
	case intake.WorkerSilent:
		return e.workerSilent(ctx, tx, fact)
	case intake.WorkerBackgroundStalled:
		return e.workerBackgroundStalled(ctx, tx, fact)
	case intake.ControllerTick:
		if err := e.keepStaleTodo(ctx, tx, fact.Observed); err != nil {
			return intake.Result{}, err
		}
		return e.statusRepairTick(ctx, tx)
	case intake.EntrySweep:
		return intake.Result{}, e.expireDeferredReviews(ctx, tx)
	default:
		return intake.Result{}, nil
	}
}

var binaryUnits = []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}

var acceptanceHolds = map[string]holdTexts{
	signOffChildInWorkflow: {
		holding: beneathHolding,
		refusals: map[architectAct]string{
			actSignOff:   "%[1]s is not accepted while " + beneathHolding + ": %[2]s. " + beneathAccepted + ", on a head that need not carry its children's merges, once each check a role runs has a pass at that head whose observed line names a base commit that carries every needed child's merge. Run each one to done: unless the pull request of %[1]s has merged, the next admission pass moves it to awaiting_children, and once no child under it is open it goes back by itself to the start it held%[3]s; otherwise sign off again. " + endChildrenFirst("acceptance"),
			actCloseRoot: "%[1]s is not closed while " + beneathHolding + ": %[2]s. Closing it would linger the tree and stop them mid-turn. Close the tree again when each of them has left the workflow. " + endChildrenFirst("close"),
		},
		retro:      beneathAccepted + ". Run each one to done, or end it.",
		childRules: true,
	},
	signOffRestingRoot: {
		holding: restingHolding,
		refusals: map[architectAct]string{
			actSignOff:   "%[1]s is not accepted while " + restingHolding + ": %[2]s. " + restingAcceptedAfter + " Sign off again once each one is done or out of the workflow",
			actCloseRoot: "%[1]s is not closed while " + restingHolding + ": %[2]s. " + restingAfter + " closes after them. " + restingTreeMover + " Close the tree again once each one is done or out of the workflow",
		},
		retro: restingAcceptedAfter,
	},
	signOffChildOpen: {
		holding: openChildHolding,
		refusals: map[architectAct]string{
			actSignOff:   "%[1]s is not accepted while " + openChildHolding + ": %[2]s. " + childrenAcceptedAfter + " Unless the pull request of %[1]s has merged, the next admission pass moves it to awaiting_children, and once no child under it is open it goes back by itself to the start it held%[3]s; otherwise sign off again. " + ownTreeChildMover + " " + endChildrenFirst("acceptance"),
			actCloseRoot: "%[1]s is not closed while " + openChildHolding + ": %[2]s. A parent closes after its children, and a child that was never released holds the close until it is done or in icebox: close the tree again once none of them is open. " + otherProjectChild + " " + ownTreeChildMover + " " + endChildrenFirst("close"),
		},
		retro:      childrenAcceptedAfter + " " + ownTreeChildMover,
		childRules: true,
	},
}
