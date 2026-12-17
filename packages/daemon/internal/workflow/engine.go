// Package workflow applies the daemon-owned phase transition table inside intake's transaction.
package workflow

import (
	"context"
	"log/slog"
	"slices"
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
	On     string   // the event it stands on
	Moves  []string // empty selects every backward move
	Every  int
	Roles  []claim.Role
	Prompt string // the words, read at boot
}

// HookEventWorkBack is the one event a hook of this engine stands on: an issue's work went back
// a phase, which the daemon counts by the move's own `<from>-<to>` pair (phase.MovePairs).
// It is the word the configuration spells as well (config.HookEventWorkBack), written out again
// here because this package imports no configuration: a hook reaches the engine with its event
// as the operator wrote it, and recordPass fires the hooks that name this one.
const HookEventWorkBack = "work_back"

const defaultFixesCI = false

// Config supplies the project-scoped workflow limits and the clock used only to stamp durable
// outbox deadlines. Zero limits take their shipped defaults.
type Config struct {
	// Project is the project key, which is what the record's own tables hold: an issue's
	// `project`, a production check's, the Dispatch mirror's.
	Project string
	// Pods is the daemon's record of the project's released pods, which the wakes read and write
	// (Pods, wake.go). It holds the project as the claim-keyed tables spell it, derived from
	// Project once where it is built (store.Store.PodRecordsOf), so this configuration carries
	// one spelling of the project and a wake can file no row under another. Nil, as in every
	// engine built without the pod tables, wakes nothing and records no listener report.
	Pods Pods
	// IssueLocks is the daemon's one coordination of the writers of an issue's Dispatch status
	// (issuelock.Locks), which the API's sign_off and close_root hold from their read of Dispatch
	// until their fact commits. The status repair asks it, and never waits on it, since it runs
	// under the fact lock those acts' facts wait for (correctStatuses). Nil, as in every engine a
	// test builds without one, has no acceptance under way.
	IssueLocks *issuelock.Locks
	// Steps are the design-gate steps the deployment gates (config.Gates.Steps), in the order a
	// root's architect takes them. Every hold the gate puts on a tree's work reads the whole list
	// (classify.DesignGatesOpen), and the empty list gates no step, which is `gates.design: off`.
	Steps          []record.DesignStep
	ReviewRoundCap int
	Linger         time.Duration
	// WorkerSilence is the deployment's `worker_silence_minutes` (config.Config.WorkerSilence):
	// the bound the fire of an owner's backstop judges the owner silent against, as the periodic
	// pass judges it with the bound its fact carries (ownerBackstopFired, ownerSilent). Zero, as
	// in an engine built without it, judges every owner whose report explains no wait silent at
	// the fire.
	WorkerSilence time.Duration
	// ProductionCheckBound is how long a production check runs from its opening before its last
	// look (config.Config.ProductionCheckBound, `production_check_hours`): the check's bound_at is
	// its open plus this. Zero takes the shipped 14 days.
	ProductionCheckBound time.Duration
	// ProductionCheckRole is the project's `production_check` (config.Project.ProductionCheck):
	// the role that works the production check a merged issue's close waits for, and empty for the
	// project that opens none. It decides the checks opened under this configuration, never one
	// already open, whose role its own row holds.
	ProductionCheckRole claim.Role
	// DefaultSteps are the project's default steps (config.Project.RunsByDefault): the steps of
	// the one task default of an issue whose owner gives no plan or whose experiment's group takes
	// none, and of a task whose block names neither steps nor a sub-owner. Nil takes the steps of
	// a project that names none.
	DefaultSteps []plan.Step
	// FixesCI decides a run's first fix choice when its first plan is taken.
	// Nil takes defaultFixesCI. A selected choice is kept under either setting.
	FixesCI *bool
	// Deployment is the roles a step may name, each with its type, its model and its harness, as
	// the deployment this engine is given defines them, with the models it lists: a stored step
	// takes the type plan.RolesOf gives its role, the plan's own role's before the deployment's
	// (planSteps), and a task with a step of a role neither it nor the plan in force defines, or of
	// a role of the plan on a model it does not list, stops (Walk.lostAt). A Config that sets no
	// roles takes Legion's own (plan.BuiltinRoles). The daemon gives its engine the settings'
	// deployment (config.Config.Deployment): Legion's own roles and each role of `roles`.
	Deployment plan.Deployment
	Clock      func() time.Time
	// ReviewAppLogin is the review App's bot login (<slug>[bot]) from its boot token lease. A review
	// it submits is the reviewer's own only when its Legion footer also names the session the
	// reviewer's claim records (byReviewer), and only then does it decide a round whatever GitHub
	// gives its bot account (DecidesRound) or answer a round the reviewer left undecided
	// (reviewersAnswer); while that claim records no session, it waits (RefusedWhileNoSession). A
	// push by it is recorded as the review App's (record.ClassifiedPush.ByReviewApp). Empty matches
	// no one. A workflow boot never leaves it empty: it refuses a review App that names no login
	// (daemon.appLoginsAtBoot).
	ReviewAppLogin string
	// Repositories is the daemon's in-memory view of the project's repositories, which the workflow
	// records an issue's repository and default branch from when it first records the issue.
	Repositories Repositories
	// RepositoryRenames is the deployment's repository equivalence (`repository_renames`,
	// config.Config.RepositoryRenames): wherever the engine compares a repository's name — an
	// issue's recorded one against a GitHub fact's, a check's against the build's — the two names
	// of a configured rename are one repository, since GitHub's events name the repository a
	// transfer moved to while the records keep the name they were written under. The zero value,
	// which answers exactly as a comparison without case does, while none is configured.
	RepositoryRenames ghrepo.Renames
	// NoteUnread is told, inside the fact's transaction, of each issue the workflow did not record
	// because its repository resolved Unread (left out for now, GitHub not answering its
	// installation read, or its read of the repository's name and default branch): the daemon
	// takes it into that repository's recovery whatever it resolves to by then. It keeps no state
	// of the issue's own. Nil notes none.
	NoteUnread func(key, resolved string)
	// HearRepository is told, inside the transaction that writes a new issue record or corrects
	// a record onto another repository (ApplyRepositoryChange), of the repository GitHub spells
	// that record's: the daemon has GitHub intake hear it and the runtime keep a repository
	// cache of it from that moment, on the transaction's commit, so the first issue on a
	// repository gets the same event and cache service as every later one (daemon's
	// hearRecorded). It is told every recording and every correction, including one on a
	// repository already heard, which costs the daemon one comparison. Nil tells none.
	HearRepository func(ctx context.Context, repo string)
	// LinksTaken is told, inside the transaction that replaces an issue's links to pull requests
	// (takeLinks), the issue and the whole of its links as written, each of its own repository in
	// the issue's spelling: the daemon replaces the issue's entries in the intake decoder's index
	// (intake.Consumers.ReplaceLinks) and hears each linked repository once the transaction has
	// committed (store.OnCommit, daemon's linksTaken). Nil tells none.
	LinksTaken func(ctx context.Context, issue string, links []record.PullRequestLink)
	// FollowIssue is asked, on the commit of a fact whose correction ApplyRepositoryChange did not
	// write, for a follow of that issue where nothing else asked one: the record's repository
	// moved after the fact was prepared (intake.DispatchIssue.PreparedAgainst), or the fact was
	// prepared while the issue had no record, or while its record held no repository, and so
	// carries no read of GitHub for the repository Dispatch moves it onto. The daemon reads
	// Dispatch's resolution of it and GitHub again (workflowRuntime.requestFollowOf), so the
	// record still ends on what Dispatch resolves.
	// Asked from that transaction's commit hook, it is asked exactly when the skip is committed,
	// and a transaction rolled back asks nothing. A process that stops between that commit and
	// the hook loses only the ask: its next boot's listing has every recorded issue Dispatch
	// resolves to another repository than its record names followed (the daemon's
	// prepareRecorded, requestFollow). Nil asks for none, which is a test that drives its follows
	// itself.
	FollowIssue func(key string)
	// ReadMergeState is asked, on the commit of a fact of one pull request that owes a read of
	// GitHub's merge state (askMergeState, by mergeStateOwed; mergeForwardAfterFix), to read it for
	// the pull request's head, named by its repository and its number (PullRequestKey): a fact that
	// leaves a review round waiting on GitHub's answer, which is what moves an approved issue on to
	// its task's next step; a technical review recorded on a confirmed conflicting head; a CI
	// settlement of the head that settlementRedecidesConflict owes a read for; a head move of an
	// issue still in the workflow; or the way after a fix, where a confirmed conflict deferred while
	// the fix held the task's branch is judged again. hasFix says whether the pull request's task
	// has a fix (record.Store.LatestFix), which scopes a climb's bounded retries after a failed read
	// of the record (daemon's climbMergeState). The daemon answers it with a ladder of reads
	// (workflowRuntime.queueMergeStateOf); nil asks for none, which is the API-only daemon and a
	// test that drives the reads itself.
	ReadMergeState func(pr PullRequestKey, hasFix bool)
	// ResolveReview makes the reads of GitHub a review kept while its pull request was not recorded
	// takes before the transaction that records the pull request applies it (intake's
	// ReviewResolver, ResolveKeptReview): its body restored where the normalizer capped it, and its
	// author's write access read, as the consumer reads a recorded pull request's review. Nil reads
	// nothing, and a kept review applies as it was kept, as every review applies in a daemon with no
	// review readers.
	ResolveReview func(ctx context.Context, review intake.PullRequestReview) (intake.PullRequestReview, error)
	// ReadBaseMergeStates is asked, on the commit of a push to base of repo (basePush), to read
	// GitHub's merge state for the open pull requests of active issues on that base, each named by
	// its repository and number (BaseRead). The reads are never empty and follow the order of the
	// push's walk. Each entry says whether its pull request is owed one read rather than a ladder
	// of reads (BaseRead.Once). Nil asks for none, as ReadMergeState's nil does.
	ReadBaseMergeStates func(repo, base string, reads []BaseRead)
	// BasePushed is told, on the commit of each push basePush applies, the repository GitHub sent
	// it in, its branch and the commits it moved the branch from and to (intake.BasePush.Before
	// and After), whether or not a pull request sits on the branch: the daemon learns from it the
	// commit a repository's default branch stands at, which each launch reads that repository's
	// role file at (the daemon's repositoryRoles.pushed). Nil tells none.
	BasePushed func(repo, branch, before, after string)
	// HoldCatchUp is told the outbox row of a catch-up the engine wrote held, once the fact that
	// wrote it has committed (claimReady, for an intake.ClaimReady the outbox's start row marked
	// paced): the daemon joins that row to its wake pacing's queue, where it waits its turn with
	// the role processes supervision launches, and makes it due when the pacer lets it out (the
	// daemon's catchUpPacing). nil is the pacing off, which is this package's convention for a
	// collaborator a deployment does not have, as NoteUnread is: the catch-up is then due at
	// once, exactly as every other catch-up is. The engine reads no configuration of the pacing
	// and knows no pacer; what the rate and the burst were is the outbox's to log, where the wake
	// runs (the daemon's wakeRan).
	HoldCatchUp func(id int64, issue string)
	// MessageMarked is told the claim a listener's report marked for a waiting Envoy message, with
	// the mark the store holds, once the report's fact has committed (listenerWake): the daemon
	// posts it to the claim's machine, whose waiting wake moves to the pacing's message queue
	// (supervise.MessageMarked). nil tells nobody, and the mark still stands in the store for the
	// next launch and the next boot to read.
	MessageMarked func(token claim.Token, mark time.Time)
	// PublishRoleHolders queues the role-holder publication of issue, due at nextAt, and wakes the
	// issue's board lane once the fact's transaction commits: the one queue-and-wake path, which the
	// daemon wires to workflowRuntime.enqueueRoleHolders (store.EnqueueRoleHolders, then the board
	// lane's wake on commit). enter calls it when a phase worker's entry moves the step's worker to a
	// different claim, so Dispatch's fold reaches the claim that works the step now rather than wait
	// for the next outbox sweep. Nil queues and wakes nothing: an engine built without a workflow's
	// outbox, and every test that drives no publication.
	PublishRoleHolders func(ctx context.Context, tx pgx.Tx, issue string, nextAt time.Time) error
	// Hooks are the deployment's hooks (`hooks`, config.Config.Hooks), each put in front of the
	// roles it names every Every moves back of what it selects. The empty list fires nothing:
	// the one hook a deployment that writes no key runs is the configuration's default
	// (config.DefaultHooks), never this engine's, so a deployment that configures none gets
	// none. Every hook's words arrive resolved, so the engine never reads a file and never sees
	// a path.
	Hooks []Hook
	// Experiments are the project's declared experiments (config.Project.ExperimentsDeclared),
	// of which every issue-unit one is drawn for each issue this engine records for the first
	// time, against that issue's own key (recordChild). Every project the loader reads declares
	// the memory experiment, whose unit is the tree and which is therefore drawn where a tree is
	// opened and never here, so a project that declares no experiment of its own has this engine
	// draw nothing. ExperimentSource is the random source a `random` mode is drawn with: nil is
	// experiment.CryptoSource, the daemon's own, and a test hands in one of its own. It is the one
	// source of the daemon's draws: admission draws the trees and issues it records with it too
	// (Engine.ExperimentSource).
	Experiments      []config.Experiment
	ExperimentSource func(uint64) (uint64, error)
	// StepAgent is the daemon's read of the agent of a step at the moment the engine writes the
	// step's end (endRun): the session its claim records and the model that answered it last in
	// that session (supervise.Machine.LastAnswer), read from the claim's machine without waiting
	// on a decision in flight. tx is the fact's own transaction, which holds the fact lock: a read
	// the agent's record needs is made in it, never on another connection and never a write. Nil
	// reads nothing, so a record names no session and no model, which is the API-only daemon and
	// every test that reads no agent.
	StepAgent func(ctx context.Context, tx pgx.Tx, agent claim.Token) StepAgent
	// TestingLeavesCI is whether the testing move leaves out each check a CI job runs, the one
	// whose state names its job's case (judgeStates' leaveCI). False reads every check, including
	// those a CI job runs, save in a run that takes a fix (record.Store.RunFixesCI), whose checks a
	// CI job runs are the fix rule's (judgeTested). The daemon wires it false (engineConfig).
	TestingLeavesCI bool
	// SlotRule is the slot rule this engine's transitions read (record.SlotRule): the slot mark
	// each start of a phase worker carries (StartOrOwe). The zero value is the daemon's own rule
	// (record.SlotRule.OrMain), which every engine a caller builds without one runs.
	SlotRule record.SlotRule
	// ReadTotals reads the totals of each live launch of agents, before a fact's transaction
	// (ReadFact), and waits for the writes of their launches' final totals a step's end reads in
	// the store (stepSpans), all within one bound of 5 s. It answers each read that gave totals, and
	// the launches whose read marked their final totals as on the way (FactPendingFinals), which a
	// step's end awaits where they are still live. A step's start and end use these reads
	// (keepStartTotals, writeCounts). Nil reads nothing, and an end then writes neither a set model
	// nor answers.
	ReadTotals func(ctx context.Context, agents []claim.Token) (FactReads, FactPendingFinals)
	// WorkspaceDir is the issue's workspace of the issue key, when it works repo: the directory the
	// runtime tells every role's process as LEGION_WORKSPACE, and the one every role's process
	// starts in. The working copy line each start and resume of a phase's worker opens its task
	// with (WorkingCopy, task, resumeText) names it for the repository the issue's record holds at
	// the composing, and names
	// the branch alone for a record that holds no repository, every launch of which the daemon
	// refuses; every send of such a task names it again for the repository the process it goes to
	// works (Engine.WorkingCopyAtSend), the zero Repository for a launch that named none, so a task
	// kept across a correction of the issue's repository names the workspace that process is in.
	// Asked for the name of the working copy of a task on a branch of its own, <KEY>.<part> in place
	// of key (workingCopyName), it is the directory beside the issue's workspace, which each start
	// of that task names (taskWorkingCopy) and each send names again. A fix's own working copy is
	// beside the task's (fixDirAt), which the fix's task names. The daemon reads it from the
	// runtime it runs (engineWorkspaceDir in internal/daemon), the one place each runtime puts that
	// directory. Nil, or "" for a key and a repository, names no directory, and the task names the
	// branch alone: an API-only daemon and every test that runs no runtime.
	WorkspaceDir WorkspaceDir
}

// Engine interprets the table of each issue's walk (Walk: Table, or the table of its plan's line)
// and writes only records and outbox rows through the supplied Store.
type Engine struct {
	store      record.Store
	cfg        Config
	log        *slog.Logger
	claimRoles []claim.Role
	// droppedSettlements is the identities of the checks settlements whose drop checks has logged,
	// the last intake.DroppedSettlementsKept of them (logDroppedSettlement). It is marked once a
	// fact's transaction commits, and facts commit on each consumer's goroutine and the API's, so
	// the set takes its own lock (intake.RecentKeys).
	droppedSettlements *intake.RecentKeys[intake.SettlementIdentity]
	// bootSource and bootEvent name the fact of this process's boot that a merge in merging, the
	// close of an issue in verifying and the opening of its production checks wait for (AwaitBoot),
	// "" for none; bootTaken is set once a transaction that found that fact applied has committed,
	// after which it is read no more (awaitsBoot).
	bootSource, bootEvent string
	bootTaken             atomic.Bool
	// unprovedStarts counts the merger's starts since this engine was built that carry no sign-off
	// mark because the backfill could not prove their sign-off (logUnprovedStart), each counted
	// once its move has committed. The daemon builds one engine at each boot.
	unprovedStarts atomic.Int64
}

var _ intake.Handler = (*Engine)(nil)

// New constructs a workflow engine, taking the shipped review round cap, production check bound,
// default steps, deployment and clock for every one of them a caller omits, and the daemon's own
// slot rule (record.MainRule) where it names none. A deployment it takes is a fresh map of
// Legion's own roles for each engine, so a role one engine adds reaches no other.
func New(store record.Store, cfg Config, log *slog.Logger) *Engine {
	if cfg.ReviewRoundCap <= 0 {
		cfg.ReviewRoundCap = 3
	}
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
	return &Engine{store: store, cfg: cfg, log: log, claimRoles: pods.ClaimRolesOf(cfg.Deployment),
		droppedSettlements: intake.NewRecentKeys[intake.SettlementIdentity](intake.DroppedSettlementsKept)}
}

func (e *Engine) now() time.Time { return e.cfg.Clock().UTC() }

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
	result, err := e.applyAndFix(ctx, tx, fact)
	if err != nil || result.Refusal != nil {
		return result, err
	}
	return result, e.askMergeState(ctx, tx, fact)
}

// applyAndFix is the fact's handler (apply), then the fix rule (fixRule) over every issue the
// handler wrote (record.IssuesWritten), the issue the fact names (intake.IssueOf), and the issue
// its review resolved to (resolvedIssue), each once, in the fact's own transaction: whatever the
// handler wrote of the issue's check states, its head or where its task stands, the rule reads it
// as the fact leaves it. A review names its issue only through its pull request, so its handler
// hands the issue it resolved to this one call: an approval that moves a task into its retro is
// followed by the rule's read of that task's end in the review's own transaction. Pull request
// facts, including pushes that reach several recorded pull requests, name no issue themselves;
// their writes identify each issue whose task's head the rule reads. A fact the handler refused,
// left unspent or answered as a duplicate wrote nothing, and the rule writes nothing beside it.
func (e *Engine) applyAndFix(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	resolved := new(string)
	result, err := e.apply(context.WithValue(ctx, resolvedIssueKey{}, resolved), tx, fact)
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
		return result, err
	}
	keys := record.IssuesWritten(ctx)
	if key, ok := intake.IssueOf(fact); ok && !slices.Contains(keys, key) {
		keys = append(keys, key)
	}
	if *resolved != "" && !slices.Contains(keys, *resolved) {
		keys = append(keys, *resolved)
	}
	// Pull request facts, including pushes that reach several recorded pull requests, name no
	// issue on the fact itself. Their writes identify every task whose head the rule must read.
	for _, key := range keys {
		if err := e.fixRule(ctx, tx, key); err != nil {
			return intake.Result{}, err
		}
	}
	return result, nil
}

// resolvedIssueKey is the context key of the issue a fact that names none was resolved to by its
// handler (resolvedIssue), which applyAndFix reads for the fix rule.
type resolvedIssueKey struct{}

// resolvedIssue tells applyAndFix that the fact being applied, which names no issue itself
// (intake.IssueOf), is of key: a review, resolved through its pull request. Outside applyAndFix it
// does nothing.
func resolvedIssue(ctx context.Context, key string) {
	if holder, ok := ctx.Value(resolvedIssueKey{}).(*string); ok {
		*holder = key
	}
}

// apply is the handler of each fact the workflow takes, one case for each fact type, which a test
// of the end of a step's run reads from this file (admit's TestEveryWayOutOfAStepEndsItsRun).
func (e *Engine) apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	// An architect's request is judged again on the record as the fact reads it before its
	// handler runs (requestRefusal); its refusal writes nothing and is left unspent.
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
	case intake.HandoffComplete:
		return e.handoff(ctx, tx, fact)
	case intake.DispatchCheckState:
		return e.checkState(ctx, tx, fact)
	case intake.FixJobRead:
		return e.fixJobRead(ctx, tx, fact)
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
		// A task's branch is also the base of the pull request of each task that needs it (one
		// need: its pull request is based on that need's branch), and a push on it is the only
		// notice that base moved. The push decodes as this branch's own Push, since the branch is
		// an issue's (intake's decodePush), so it is a base push of the pull requests on that
		// branch as well; a branch no pull request is based on finds none.
		_, err = e.basePush(ctx, tx, intake.BasePush{Repo: fact.Repo, Branch: fact.Branch, Before: fact.Before, After: fact.After})
		return result, err
	case intake.BasePush:
		return e.basePush(ctx, tx, fact)
	case intake.PullRequestChecks:
		// A settlement on the head of a released pod's pull request wakes that pod before the
		// settlement is applied, so the woken role's task names the settlement this very
		// transaction records (wakeOnSettlement).
		// The claims it woke are told no role message of that settlement: their wake tasks already
		// name it (tellChecks).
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
	case intake.PullRequestDequeued:
		return e.dequeued(ctx, tx, fact)
	case intake.PullRequestReviewRequests:
		// It records nothing: the read it asks for (askMergeState) counts the requests.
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
	case intake.TestingHeadUnread:
		return e.testingHeadUnread(ctx, tx, fact)
	case intake.TestingFenceUnmet:
		return e.testingFenceUnmet(ctx, tx, fact)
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
		// The turn's todo readings are judged before the status repair, whose sweep retires the
		// identities of next changes' todo writes the record has passed.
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

// binaryUnits are the units binarySize writes a size of a KiB or more in, smallest first.
var binaryUnits = []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}

// acceptanceHolds is the texts of each hold acceptanceHeld answers, by its code: the one place a
// hold's words are written, which its refusals (acceptanceHold.refusal), the words naming what
// holds a parent before its retro (acceptanceHold.holding) and that parent's retro-held notice
// (retroHeldNotice) all read. So a hold added to acceptanceHeld is written here for each of them,
// which TestEveryAcceptanceHoldRefusesBothActs holds every entry to, and one the table misses for
// an act still refuses that act (acceptanceHold.refusal).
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
