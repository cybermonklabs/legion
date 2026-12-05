package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchblocks"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	// outboxDeliveryPrefix namespaces a delivery id the outbox mints from its row id, so a row's
	// id cannot collide with a minted one. What a delivery is for is its phase, not its id: the
	// id is rotated by a prompt retry.
	outboxDeliveryPrefix = "outbox:"
	// outboxLease is how long a claim holds a row, and the sweep's default interval
	// (sweepInterval, outbox_lanes.go): a running row renews its lease every third of it, and a
	// sweep at most this far apart finds a lapsed row within one more. A lease lapses on a run that
	// ended without its finish or retry recorded, and it can lapse while the database answers too,
	// on a run whose renewals are held back past it, as in a process the scheduler stalls. Such a
	// run still goes on to its settle. One that ends after the last lease its renewal committed (the
	// claim's own if none did) is logged at Warn (runRow); a lapse that a later renewal heals is not
	// logged, since a renewal matches on the token alone (record.Store.RenewOutboxLease) and moves
	// the lapsed lease ahead again. A drop of the issue's catch-ups keeps a catch-up naming kept
	// decisions while its claim stands (record.Store.DropCatchUps).
	outboxLease = 30 * time.Second
	// outboxSettleTimeout bounds a row's finish or retry once the daemon's stop has cancelled the
	// lane's context: the row's effect ran, and a settle that waits for the stop's context would
	// never be recorded, leaving the row to run again at the next boot as though it had not.
	outboxSettleTimeout = 5 * time.Second
	// heldWarnAfter is how long a due lifecycle row waits behind its issue's running lifecycle row
	// before the running row's lease renewal logs it: a start pulling an image holds the stop
	// behind it for a minute without anything being wrong, and longer than this an operator
	// should look at what the running row is doing.
	heldWarnAfter   = 2 * time.Minute
	messageReadSkew = 5 * time.Second
	// waitWarnAttempts is when a waiting row is logged as a warning: past the backoff's climb to
	// its cap, a wait of about two minutes, what it waits on is not ending on its own, and an
	// operator should look. A wait that ends on its own (routineWait) stays debug at every
	// attempt.
	waitWarnAttempts = 7
	// branchRowTimeout bounds the GitHub calls of one issue_branch or task_branch row, its
	// token's mint with them: the row runs on its issue's lifecycle lane, one row at a time, so a
	// call GitHub never answers would hold the lane and every later lifecycle row of the issue
	// behind it — the starts that wait for the branch first of all.
	branchRowTimeout = 30 * time.Second
)

// outbox runs each effect that the workflow transaction committed, one lane per issue and kind of
// work (outbox_lanes.go). Claiming and finishing have separate transactions so a slow external
// service never holds an issue transition lock.
type outbox struct {
	// pool is the daemon's guarded pool (store.Pool): each lane opens its transactions on it
	// under a hold mark of the lane's own (runLane), so a row's work that asks for a second
	// connection while its transaction holds one is refused at that call
	// (store.ErrNestedAcquire). A transaction whose body calls a transaction-owning trees method
	// opens on trees.Pool(), so that method joins it even in a rig whose tree store is separate.
	pool       *store.Pool
	records    record.Store
	dispatch   dispatch.Client
	notices    outboxNotices
	catchUps   *catchUpPacing
	supervisor *supervisor
	trees      outboxTrees
	tokens     appauth.Tokens
	handlers   []intake.Handler
	// prepare readies Dispatch's answer to a landed status write of an issue the daemon records
	// nothing of, as that issue's event is readied (workflowRuntime.prepareObserved), before it is
	// applied as the daemon's own write (applyUnrecordedWrite); nil applies the answer as it is.
	// attach sets it.
	prepare func(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error)
	// Only a broker-enabled outbox may claim or send controller publications.
	putProjectController func(context.Context, string, *string, int64) (dispatch.ProjectControllerRecord, error)
	project              string
	// dispatchProject is the Dispatch project whose issues' rows this outbox claims: the database
	// is shared, and another project's rows are another daemon's.
	dispatchProject string
	stateDir        string
	// gatedSteps are the design-gate steps the project gates (gates.design), which a root
	// architect's catch-up this runner delivers states (readNoticeTree, workflow.TreeCatchUp; a
	// child's catch-up states none), whose standing gate a root's facts read
	// (classify.StandingGate), and whose kept approval pair a root architect's start task names. A
	// hand-over writes its catch-up through the engine, with the engine's own steps. A test that
	// builds the runner by hand and leaves it nil holds the list of a deployment that gates no
	// step: the single step spec, which no person approves (record.RequiredSteps).
	gatedSteps []record.DesignStep
	// engine is the workflow engine, which attach sets: a hand-over of what a tree keeps writes its
	// catch-up through it and tells the owner its owed acceptance after it (workflow's
	// Engine.HandOverKept, Engine.CatchUpTheTreesOwed), in the settlement's own transaction. A runner
	// a test builds by hand that reaches a hand-over sets it too; a hand-over with none fails.
	engine *workflow.Engine
	log    *slog.Logger
	// backstop is how long after a release its one open phase's worker is woken whatever else
	// happens (config.IdleReleaseConfig.Backstop, `backstop_minutes`); zero where the deployment
	// releases no pod, and then a release arms none.
	backstop time.Duration
	// mergeReads is the pass every merge read of this daemon spends its GET attempts from
	// (mergeRead): eight a pass, across every issue whose read is pending.
	mergeReads mergeReadPassCount
	// idleReleases is whether the deployment's idle release runs (attachIdleRelease sets it), so
	// the idle rule for a pod with no live claim ends a start's wait for a pod built before its
	// role. False is off (idle_minutes: 0, or a runtime with no issue pods), and then such a wait
	// where no claim records a pod, a process in it or a launch that waits on it, is told to the
	// controller (podlessWaitNotice).
	idleReleases bool
	// readPullRequest reads one pull request from GitHub (one GET /pulls/{number}) and answers the
	// implement App's client of its repository with it; applyMergeability applies what that read
	// says about merging the head, reading the base's rules with that client on a conflicting
	// answer, under the event id it is handed, and answers the fact it applied, which can be a
	// later GraphQL answer than the read's; and mergeStateWait is how long a read row waits
	// before it reads again. The two rows that read a pull request use them: the merge-queue read
	// (mergeQueueRead) and the second read of a conflicting head (conflictConfirm), whose every
	// read is bounded by issueRead. queueMergeStateFollow hands an issue's pull request, as the
	// row's own read of the record held it, to the merge-state reader to follow GitHub's merge
	// state for, which the second read does when its last attempt read no answer. All four are the
	// workflow runtime's own
	// (workflowRuntime.readPullRequest, workflowRuntime.applyMergeability,
	// workflowRuntime.mergeStateWait, workflowRuntime.queueMergeStateFollow), set by attach after
	// newOutbox, so the outbox reads GitHub and applies its answer as the per-issue read does, a
	// whole-daemon test cuts the wait through the runtime's own field (mergeStateRetry), and the
	// reads that follow the second read are the runtime's ladder's own. A test that builds the
	// outbox by hand leaves them nil, and a read row then fails with an error that names the
	// missing read.
	readPullRequest       func(context.Context, record.PullRequest) (githubrest.Client, githubPullRequest, error)
	applyMergeability     func(ctx context.Context, github githubrest.Client, pr record.PullRequest, pull githubPullRequest, readAt time.Time, eventID string) (intake.PullRequestMergeability, error)
	mergeStateWait        func() time.Duration
	queueMergeStateFollow func(issue string, follow *record.PullRequest)
	// deployment is the roles a step can name as the running workflow engine holds them
	// (workflow.Engine.Deployment), which attach takes from the runtime's engine. It is read when
	// judging merge-forward messages (workflow.MergeForwardAt): a row queued for a role of the
	// deployment, by this daemon or by one before a restart, that the running engine's deployment
	// does not define ends undelivered. The zero value, in an outbox a test builds by hand or
	// attaches with no engine, defines no role of the deployment, so a row to a role of the
	// deployment ends undelivered while a row to one of Legion's own roles is judged the same
	// either way.
	deployment stepplan.Deployment
	// podEnded is what the end of an issue's pod runs, for the issues whose pod ended: the drop of
	// a repository kept for each (workflowRuntime.dropLaunchedRepository) and this release's
	// one-time rename pass over them (workflowRuntime.podEndsOn, renamePass). It runs at two
	// places only, each once the runtime's own call has answered that the pod is gone: an idle
	// release's teardown, after ReleaseIssue returns and before the release's mark is cleared
	// (releaseIssue); and an issue close, after SuspendIssue returns nil on a close neither its
	// fence nor the store refused, or under a runtime that runs no pod (tmux) on a close its fence
	// did not refuse (suspendIssue, the record.IssueSuspend case of execute): each issue's own
	// close, since no close ends the pods of a tree (R17 of dispatch://INFRA-3320). Never after a
	// pod update's ReplacePod, which starts the next pod at once. Set by attach after newOutbox; a
	// test that builds the outbox by hand leaves it nil, and the end of a pod then runs nothing.
	podEnded func(context.Context, []string)
	// noteUnknownChain has R16's re-read read a key's Dispatch chain (the runtime's unknownChains,
	// which wakes rereadChains): a re-parent seed that waits on its parent's chain notes that parent
	// (seedReparent), and a notice whose owner walk waits on an unknown chain notes its issue
	// (deliverNotice). attach sets it; nil, in an outbox a test builds by hand, notes nothing.
	noteUnknownChain func(key string)
	// now is the moment a row is listed, claimed, renewed and retried at; clock arms the lanes'
	// timers — the sweep's, a lane's wait for its next due row, a running row's lease renewal.
	// Both are the wall clock in production, and a test holds both still (heldClock). A test that
	// builds the outbox by hand and only drains it (RunOnce) leaves clock nil, which is the wall
	// clock (timers).
	now   func() time.Time
	clock supervise.Clock
	// sweepEvery is how often Run sweeps the lanes (sweepInterval): zero is outboxLease, the
	// daemon's. A whole-daemon test that changes a row behind the daemon — a lease it lets lapse, a
	// backoff it makes due — sets it short through overrides.outboxSweep (attach), so the row runs
	// at the next sweep rather than up to outboxLease of the wall clock later.
	sweepEvery time.Duration
	provision  func(context.Context, workspace.Request) (workspace.Workspace, error)
	// remove removes a workspace from the daemon's host, handed its repository's store lock, which
	// it holds for every step on the shared clone and lets go before it deletes the workspace's
	// files (workspace.Remove).
	remove func(context.Context, workspace.Workspace, sync.Locker) error
	// checkedOut is whether a workspace on the daemon's host finished its checkout
	// (workspace.CheckedOut): a launch provisions one that did not, and one that did but still
	// carries a checkout marker (unprovisioned, ensureWorkspace).
	checkedOut func(context.Context, workspace.Workspace) (bool, error)
	// provisionReview makes a reviewer's own clone on the daemon's host, handed the shared clone's
	// store lock and the checkout places (workspace.ProvisionReviewClone): ensureReviewClone.
	provisionReview func(context.Context, workspace.ReviewRequest) error
	// provisions orders the workspace provisions and removals (provisionLocks): up to
	// provisionConcurrency checkouts at once, one at a time per issue, and one command at a time
	// on each repository's shared clone but for the checkouts — the clone's `jj git fetch`, its
	// git configuration and its bookmarks corrupt or refuse when two write at once. Lanes and
	// launches run issues side by side, so several issues' provisions are in flight together.
	provisions provisionLocks
	// githubAPI is the GitHub REST root a row's GitHub call is made under — an issue_branch row's
	// create: the workflow's (workflowRuntime.githubAPI), which empty, in production, is
	// https://api.github.com.
	githubAPI string
	// repositories is the daemon's view of the project's repositories, which the outbox reads for
	// the deployment's repository equivalence alone (`repository_renames`): which repository
	// GitHub holds a recorded one under now, for the token and the address of every GitHub call
	// it makes (serving). Nil in a test that configures neither, where a recorded repository is
	// served under its own name.
	repositories *repositories
	// privateNameRules is the deployment's private-name rule file as boot compiled it
	// (plan.privateNameRules), which every branch write of the outbox runs before it writes: an
	// issue branch's or a task branch's create over its ref name (ghbranch.Create), and each merge
	// of a task branch's join over its commit message (ghbranch.Merge). Set by attach after
	// newOutbox. Nil where the deployment names no rule file, and in a test that builds the outbox
	// by hand: the write then runs no private-name rule.
	privateNameRules *leakguard.RuleSet
	// limits is every GitHub rate limit a row met, by the budget it exhausted, held until its
	// deadline: a row that spends one of those budgets waits for the latest deadline among them
	// (standingLimit) rather than meet a limit again. The lanes run rows on many goroutines, so
	// limitsMu guards it (deferral, noteLimit).
	limitsMu sync.Mutex
	limits   map[githubrest.Budget]rateLimit
	// hold answers whether a claimed row is put back unrun for now, due again outboxHoldRecheck
	// later (runRow): a test's seam alone (overrides.holdOutbox), nil in production and in every
	// outbox a test builds by hand, which holds nothing.
	hold func(record.OutboxRow) bool
	// statusRowChecked and statusRowRead are a test's seams in a status row's run
	// (overrides.statusRowChecked, overrides.statusRowRead): the first runs once the row's run and
	// phase entry have passed their check and before the row reads Dispatch, the second after
	// each read a write is fenced on, before the row waits for the record to see that read's
	// sequence, handed it. A test holds a row at either until it has moved the issue. nil, in
	// production and in every outbox a test builds by hand, runs nothing.
	statusRowChecked func(ctx context.Context, row record.OutboxRow)
	statusRowRead    func(ctx context.Context, row record.OutboxRow, seq int64)
	// seenWait is how long a status row's run waits for the record to see the sequence its read
	// gave before it reads the issue's event log instead (awaitSeen): statusSeenWait in
	// production, and zero in an outbox a test builds by hand, which reads the log at once.
	seenWait time.Duration
	// scopeTold is whether this daemon's run has queued the controller's status-scope notice, of
	// which it queues one for all three refusals it is told of (tellStatusScopeOnce).
	scopeTold atomic.Bool
	// beforeStartTask runs before a start hands its claim the task its row carries (supervise's
	// start op): a test's seam alone (overrides.beforeStartTask), nil in production and in every
	// outbox a test builds by hand, which runs nothing.
	beforeStartTask func(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest)
	// beforeStatusWrite is told of each Dispatch status row this outbox executes, before it reads
	// or writes anything of Dispatch for it: the fact that queued the row has committed, so the
	// daemon records the move while Dispatch may not show it yet. A test's seam alone
	// (overrides.beforeOutboxStatusWrite), on the lane's goroutine, so the row waits for it to
	// return; nil in production and in every outbox a test builds by hand, which tells no one.
	beforeStatusWrite func(record.OutboxRow)
	// issueLocks is the daemon's one coordination of the writers of an issue's Dispatch status
	// (issuelock.Locks), which the API's sign_off and close_root hold from their read of Dispatch
	// until their fact commits: each status row takes its issue's lock around its reads and its
	// write (status). Nil, as in every outbox a test builds by hand, serializes nothing.
	issueLocks *issuelock.Locks
	// refreshPause reads the project's open pause into the daemon's flag
	// (internal/pause's Service.Refresh) at each sweep (decision 18 of dispatch://INFRA-3759), so a
	// pause made or ended through a daemon of an earlier release during an upgrade, which takes no
	// project hold, holds this daemon's launches within one sweep. nil — a daemon with no pause
	// service, a test's runner — reads nothing.
	refreshPause func(context.Context) error
	// unheldWarned is every claim publish has written its refusal's Warn line for since that
	// claim's hold last passed (a claim.Token), so a claim's held rows — one at each attempt of its
	// backoff, and several of them taking turns — write one line between them. The claim's next
	// publish the gate admits deletes it, so a later refusal is written again. It holds at most one
	// entry a claim the supervisor holds.
	unheldWarned sync.Map
	// controllerLaunched is `controller: daemon`: the daemon launches the project's controller, so
	// its claim holds the controller's role topic back (heldTopic). False is `controller: operator`.
	controllerLaunched bool
	// beforeUndeliveredEnd, where a test sets it, runs on a held message's row between the read
	// that ends the row undelivered - the workflow's rule of a merge-forward message
	// (mergeForwardMessage), a claim that failed or retired (deliverHeld), or the fence of a
	// merge-forward ask (lateMergeForwardAsk) - and the end (endUndelivered), so the test can make
	// something come in between. nil runs nothing, and no production path sets it.
	beforeUndeliveredEnd func(record.OutboxRow)
	// The lane registry (outbox_lanes.go). mu guards running, laneCtx and lanes; running is true
	// between Run's start and its stop, laneCtx is Run's context, which every lane runs under, and
	// lanes is each live lane by its key. wg counts the lane goroutines, so Run returns only once
	// every lane has.
	mu      sync.Mutex
	running bool
	laneCtx context.Context
	lanes   map[record.LaneKey]*outboxLane
	wg      sync.WaitGroup
}

// outboxNotices is the Envoy listener as the outbox uses it: its publishes (notify.Publisher) and
// the read of a role's holder (notify.HTTPPublisher.RoleHolder) that a controller notice waits on
// (controllerHolds). The read is part of the type every outbox is built with, rather than a method
// a publisher may or may not carry, so no publisher can be built into an outbox that would publish
// a controller notice without asking who holds the role: a test's publisher answers it itself.
type outboxNotices interface {
	notify.Publisher
	RoleHolder(ctx context.Context, role string) (holder, state string, err error)
}

// outboxTrees is the store's lifecycle barrier (store.Store) as the outbox runs it: an issue
// close's suspension and the cleanup of its own lifecycle that follows it, an idle release's own
// two decisions, the check of its workspace and the decline that check can record, a finished
// issue's drop of the record of its pods' disks, a stop's wait for a stored claim's machine, a
// delivery wake and the open resume that refuses one, a project pause's stop of a role and which
// pause stopped a role, and the end of a pause's hold of a pod a deletion took. The delivery
// wake's take waits for any release of the issue that still stands, not only for one that
// recorded the role (store.Store.TakeDeliveryWake): the delivery wake resumes its claim in
// process, and that resume does not wait for the release's teardown, as a workflow wake's `start`
// does. It takes nothing either while a start that brings the role back is queued, such as a
// cancel's resume.
type outboxTrees interface {
	Pool() *store.Pool
	IssueSuspension(ctx context.Context, project string, closing store.IssueClose, outOfWorkflow func(status string) bool) (bool, error)
	ReserveIssueCleanup(ctx context.Context, project, issue string, generation uint64,
		keeps func(context.Context, pgx.Tx, string) (bool, error)) (treelifecycle.Lifecycle, bool, error)
	CleanupReservedIssue(ctx context.Context, project, issue string, epoch uint64, releaser store.IssueReleaser) error
	IssueRelease(ctx context.Context, project string, release store.IssueReleased, outOfWorkflow func(status string) bool) (store.ReleaseDecision, error)
	CommitIssueRelease(ctx context.Context, project string, release store.IssueReleased, outOfWorkflow func(status string) bool) (store.ReleaseDecision, error)
	IssueReleaseStop(ctx context.Context, project, issue string, row int64) (store.ReleaseDecision, error)
	IssueReleaseCheck(ctx context.Context, project, issue string, row int64) (store.ReleaseDecision, error)
	ReleaseSuspendedClaim(ctx context.Context, project, issue string, role claim.Role, row int64) error
	CancelIssueRelease(ctx context.Context, project, issue string, woken store.ReleaseWokenRow, outOfWorkflow func(status string) bool,
		paused store.ReleaseCancelPause) (store.ReleaseCancelled, error)
	DeclineIssueRelease(ctx context.Context, project, issue string, decline store.IdleReleaseDecline, woken store.ReleaseWokenRow,
		outOfWorkflow func(status string) bool, paused store.ReleaseCancelPause) (store.ReleaseCancelled, error)
	ForgetIdleDecline(ctx context.Context, project, issue string) error
	DeclineLeftPodClose(ctx context.Context, project, issue string, decline store.IdleReleaseDecline) (bool, error)
	LeftPodTurned(ctx context.Context, project, issue string, turnStart time.Time) (bool, error)
	ReleaseIdleIssue(ctx context.Context, project, issue string, decide store.IdleReleaseDecide) (bool, error)
	ClearIssueRelease(ctx context.Context, project, issue string) error
	DeleteIssuePodDisks(ctx context.Context, issue string) error
	NoteReleaseTeardown(ctx context.Context, project, issue string, release int64, teardown store.ReleaseTeardown) error
	StoredClaimMayRun(ctx context.Context, token claim.Token, row int64) (bool, error)
	TakeDeliveryWake(ctx context.Context, project, issue string, token claim.Token, generation uint64, at time.Time, mark int64) (store.DeliveryWake, error)
	OpenPodResume(ctx context.Context, project, issue string, role claim.Role) (id, pause int64, found bool, err error)
	CancelPodBackstopsOf(ctx context.Context, project, issue string, role claim.Role) error
	ReleasedClaimsIn(ctx context.Context, project, issue string) ([]supervise.Claim, error)
	ClaimStatesIn(ctx context.Context, project, issue string) (store.ClaimStates, error)
	ArmPodBackstop(ctx context.Context, backstop store.PodWakeBackstop) error
	PauseByID(ctx context.Context, id int64) (store.Pause, error)
	EndPauseStop(ctx context.Context, pause int64, token claim.Token, end store.PauseStopEnd, at time.Time) (bool, error)
	StoppedByAPause(ctx context.Context, project, issue string, token claim.Token) (int64, error)
	EndPausePodHold(ctx context.Context, project, issue string, end store.PausePodHoldEnd, at time.Time) (bool, error)
}

// newOutbox builds the outbox. controllerLaunched is `controller: daemon` (config.ControllerLaunch),
// which decides whether the launched controller claim holds the controller's role topic back
// (heldTopic).
func newOutbox(pool *store.Pool, records record.Store, client dispatch.Client, publisher outboxNotices, supervisor *supervisor, trees outboxTrees, tokens appauth.Tokens, handlers []intake.Handler, gatedSteps []record.DesignStep, project, dispatchProject, stateDir, githubAPI string, repositories *repositories, tools map[string]string, controllerLaunched bool, log *slog.Logger) *outbox {
	if log == nil {
		log = slog.Default()
	}
	return &outbox{
		pool: pool, records: records, dispatch: client, notices: publisher, supervisor: supervisor, trees: trees, tokens: tokens,
		handlers: handlers, gatedSteps: gatedSteps, controllerLaunched: controllerLaunched,
		project: project, dispatchProject: dispatchProject, stateDir: stateDir, githubAPI: githubAPI, repositories: repositories,
		log: log, now: time.Now, clock: supervise.RealClock{}, seenWait: statusSeenWait,
		// WarmCodegraphIndexInBackground runs here, never in provisionWorkspace: every outbox
		// test injects its own `provision`, so only this production closure starts codegraph.
		provision: func(ctx context.Context, request workspace.Request) (workspace.Workspace, error) {
			provisioned, err := workspace.Provision(ctx, workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, tools), request)
			if err != nil {
				return workspace.Workspace{}, err
			}
			workspace.WarmCodegraphIndexInBackground(procgroup.NoReaper, provisioned.Dir)
			return provisioned, nil
		},
		remove: func(ctx context.Context, working workspace.Workspace, store sync.Locker) error {
			return workspace.Remove(ctx, workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, tools), working, store)
		},
		checkedOut: func(ctx context.Context, working workspace.Workspace) (bool, error) {
			return workspace.CheckedOut(ctx, workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, tools), working)
		},
		provisionReview: func(ctx context.Context, request workspace.ReviewRequest) error {
			return workspace.ProvisionReviewClone(ctx, workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, tools), request)
		},
	}
}

// publish is every executor's publish to Envoy (r.notices), and publishKept its publish with keep,
// both held to the claims this daemon supervises (heldBack). A publish to the role topic of a
// claim the daemon supervises (heldTopic) is made only while that claim holds the session it
// records (supervise.Machine.HoldsItsSession, plan E's t-e-54): a claim the boot could not suspend
// keeps its process, and that process keeps the Envoy role its session claimed, so a notice, a
// role message, a hook's prompt, an update ask, a merge-queue removal, a merge forward's message
// or a controller notice would reach a process working under another claim's session, or one no
// claim holds (review rounds 13 to 16 of #4220). Such a publish is not made and answers
// notify.ErrNoHolder, which every executor already answers its own way: a notice is held for its
// architect; a merge-queue removal, a merge forward's message, a controller notice, a hook's
// prompt or a phase-ended message inside its hour (publishKeptToRole) and a role message a
// project's pause still owes its role (heldMessageOwed) wait; and any other role message and an
// update ask finish undelivered.
// So an operator's settle of the name lets a waiting row's next attempt through, while a row that
// finished undelivered is not sent again (review round 13 of #4220, note 36). A store that does
// not answer publishes nothing and fails the attempt, which the row's backoff retries.
//
// HoldsItsSession takes no machine lock, so no publish waits out a decision in flight, a launch or
// relaunch in the runtime included (LEGION-650). The gate is here rather than in the publisher
// newOutbox is given, so every executor, and every test that builds an outbox, publishes through
// it. A kept publish is held as much as any other: its copy waits on the role's kept lane for the
// role's next live holder, and while the unheld session's process lives, that holder is it. A
// claim's role topics are held whatever its state: a retired or failed claim's unheld session may
// still be a live process the daemon no longer manages, and the Envoy listener does not yet
// withhold the role from it, so the daemon withholds its own messages. A topic of no claim this
// daemon supervises, and every other topic, is published as made.
func (r *outbox) publish(ctx context.Context, topic, message string, payload any, dedupeKey string) error {
	_, err := r.publishTo(ctx, topic, message, payload, dedupeKey)
	return err
}

// publishTo is publish answering the session the listener stored the message for, "" where its
// answer names none (notify.Publisher.Publish): the one evidence of who was told at the write, which
// a held message bound to its role's launch reads (deliverHeld).
func (r *outbox) publishTo(ctx context.Context, topic, message string, payload any, dedupeKey string) (string, error) {
	if err := r.heldBack(ctx, topic, dedupeKey); err != nil {
		return "", err
	}
	return r.notices.Publish(ctx, topic, message, payload, dedupeKey)
}

// publishKept is publish with keep (notify.Publisher.PublishKept), the publish phaseEnded and
// hookPrompt share through publishKeptToRole, held as publish is: a topic heldBack refuses is not
// published, kept or not, and answers the gate's notify.ErrNoHolder.
func (r *outbox) publishKept(ctx context.Context, topic, message string, payload any, dedupeKey string) (bool, error) {
	if err := r.heldBack(ctx, topic, dedupeKey); err != nil {
		return false, err
	}
	return r.notices.PublishKept(ctx, topic, message, payload, dedupeKey)
}

// heldBack is the gate publish and publishKept share: nil when topic may be published to, and
// otherwise why not.
func (r *outbox) heldBack(ctx context.Context, topic, dedupeKey string) error {
	if token, held := r.heldTopic(topic); held && r.supervisor != nil {
		if m, ok := r.supervisor.Machine(token); ok {
			if err := m.HoldsItsSession(ctx); err != nil {
				var refusal claim.Refusal
				if !errors.As(err, &refusal) {
					return fmt.Errorf("ask whether %s holds its session before publishing to it: %w", token, err)
				}
				// One line per claim while its hold refuses, as holdRecorded writes one per
				// refusal (warnRefusal): a held row asks again at each attempt of its backoff,
				// and several rows of one claim take turns (outbox.unheldWarned).
				if _, seen := r.unheldWarned.LoadOrStore(token, true); !seen {
					log := r.log
					if log == nil {
						log = slog.Default()
					}
					log.Warn("outbox: not publishing to a claim that records a session it does not hold",
						"topic", topic, "claim", token, "key", dedupeKey, "error", err)
				}
				return fmt.Errorf("%w: %s records a session it does not hold, so nothing is published to it: %w", notify.ErrNoHolder, token, err)
			}
			r.unheldWarned.Delete(token)
		}
	}
	return nil
}

// heldTopic is the claim whose session a publish to topic is held to (publish): the claim a role
// topic names, but for the controller's role topic under `controller: operator`. There the role is
// the operator's own controller's, so no claim the daemon launched holds it back, a launched
// controller an earlier boot retired included (stopLaunchedController); under `controller: daemon`
// the launched controller claim is the deployment's controller, since one runs per project.
func (r *outbox) heldTopic(topic string) (claim.Token, bool) {
	role, isRole := strings.CutPrefix(topic, notify.RoleTopicPrefix)
	if !isRole {
		return "", false
	}
	if !r.controllerLaunched && r.project != "" && claim.Token(role) == claim.ControllerToken(r.project) {
		return "", false
	}
	return claim.Token(role), true
}

// RunOnce drains every row of the project due now, in the order the lanes would run them within
// one issue (next_at, then id), on the caller's goroutine: the tests' synchronous drain. Production
// runs the lanes (Run, outbox_lanes.go), which this never starts. Each row is claimed by id as its
// turn comes (runRow), so a row another runner has leased since the list is skipped; and the list
// is made once, so a row that a listed row's finish makes claimable — an issue's second status
// write, once its first is done — runs on the next drain, as it did when the drain claimed a batch.
// As on a board lane, a runner without a broker publisher leaves controller publications queued.
func (r *outbox) RunOnce(ctx context.Context) error {
	if r.log == nil {
		r.log = slog.Default()
	}
	if r.pool == nil || r.records == nil {
		return errors.New("outbox requires Postgres and its record store")
	}
	rows, err := r.listDue(ctx, "", nil, r.now().UTC())
	if err != nil {
		return fmt.Errorf("list due outbox rows: %w", err)
	}
	for _, row := range rows {
		if row.Kind == record.OutboxKindProjectControllerPublish && r.putProjectController == nil {
			continue
		}
		// A claim that fails is logged by runRow and its row left for the next drain, as a lane leaves
		// it for the next wake or sweep.
		_ = r.runRow(ctx, row)
	}
	return nil
}

// outboxErrorInFull is the message of the lines that carry a failed run's whole error, in parts
// (settle, storetext.LogWhole), where the row and every other line about it keep only its start.
const outboxErrorInFull = "outbox row's error in full; the row and the lines about it keep its start"

// settle records what a row's run came to, under the lease the run held: a wait or a failure is
// retried on the row's backoff (or after the wait GitHub asks for), a failure no retry repairs is
// finished refused with its follow-up (permanentRefusal, finishRefused), and anything else is
// finished. A row whose finish or retry fails is logged and left leased: its lease expires and the
// row is due again, so one row's failed transaction never stops the rows after it.
//
// A run's error is a far side's text, which can carry a relayed command's whole stderr. Every
// line about it carries it as the row keeps it (storetext.FarSideError, record.Store.RetryOutbox),
// this function's own and finishRefused's alike, so no line holds more than a log entry takes.
// This is the one place the whole text is logged (storetext.LogWhole), once for each failed
// attempt and only when storetext.FarSideError cuts it: every failed attempt passes here once,
// retried or finished refused, and the whole text is in the log even where the retry's or the
// finish's own write then fails.
func (r *outbox) settle(ctx context.Context, row record.OutboxRow, err error) {
	if err != nil {
		r.noteLimit(row, err)
		kept := storetext.FarSideError(err.Error())
		// A failure no retry repairs is not logged as the row failing: once its finish commits,
		// finishRefused's own line says what became of the row, and a finish that does not commit
		// is logged below with it as the cause.
		permanent := permanentRefusal(row, err)
		if errors.Is(err, wait.ErrWaiting) {
			// A wait is not a failure (wait.ErrWaiting): a held notice, a suspension or start held
			// for a turn, a task behind the claim's pending delivery, a tree's cleanup reservation,
			// a close waiting for its stops, a claim release Dispatch has yet to allow, a child's
			// architect's first start waiting for its tree to run again, or a next change's start
			// waiting for the head its last pull request merged. The row runs again on its
			// backoff, logged when it first waits and as a warning once it has waited long, unless
			// the wait ends on its own.
			level := slog.LevelDebug
			switch {
			case row.Attempts == 0:
				level = slog.LevelInfo
			case row.Attempts >= waitWarnAttempts && !routineWait(err):
				level = slog.LevelWarn
			}
			r.log.Log(ctx, level, "outbox row waits", "row", row.ID, "kind", row.Kind, "issue", row.Issue,
				"attempts", row.Attempts, "error", kept)
		} else if !permanent {
			r.log.Error("outbox row failed", "row", row.ID, "kind", row.Kind, "issue", row.Issue, "error", kept)
		}
		storetext.LogWhole(r.log, outboxErrorInFull, err.Error(), "row", row.ID, "kind", row.Kind, "issue", row.Issue)
		if permanent {
			if finishErr := r.finishRefused(ctx, row, err); finishErr != nil {
				r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "error", finishErr, "cause", kept)
			}
			return
		}
		if err := r.retry(ctx, row, err); err != nil {
			r.log.Error("outbox row retry not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
		}
		return
	}
	// The state executor finished the row itself, together with the rows it published beside it,
	// in one transaction fenced on this row's lease (stateEvents): a finish here would find nothing.
	if record.LaneOf(row.Kind) == record.LaneState {
		return
	}
	if err := r.finish(ctx, row); err != nil {
		r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
	}
}

// deferral is the GitHub rate limit a row of kind would meet at now, if one stands (standingLimit),
// read under limitsMu: the lanes run rows on many goroutines, and a limit one row met holds every
// row of the kinds that spend its budget, whichever lane runs them.
func (r *outbox) deferral(kind record.OutboxKind, now time.Time) (rateLimit, bool) {
	r.limitsMu.Lock()
	defer r.limitsMu.Unlock()
	return standingLimit(r.limits, kind, now)
}

// noteLimit records the GitHub rate limit err carries, when it does, under the budget it exhausted:
// the latest deadline for a budget wins.
func (r *outbox) noteLimit(row record.OutboxRow, err error) {
	after, budget := githubrest.RetryAfter(err)
	if after <= 0 {
		return
	}
	until := r.now().UTC().Add(after)
	r.limitsMu.Lock()
	defer r.limitsMu.Unlock()
	if r.limits == nil {
		r.limits = map[githubrest.Budget]rateLimit{}
	}
	if held, ok := r.limits[budget]; !ok || until.After(held.until) {
		r.limits[budget] = rateLimit{row: row.ID, err: err, until: until}
	}
}

// finish deletes row under its lease. An owner-step row's finish also ends its notice, in the same
// transaction and only where the delete removed the row (finishOwnerStep).
func (r *outbox) finish(ctx context.Context, row record.OutboxRow) error {
	step := ownerStepOfRow(row)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if step != nil {
			return r.finishOwnerStep(ctx, tx, row, *step)
		}
		return r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	}); err != nil {
		return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
	}
	r.wakeWaitingChildren(ctx, row)
	return nil
}

// wakeWaitingChildren wakes the board lane of each issue whose write into work outboxInOrder held
// behind row, a dispatch_status row that has just finished (record.WaitingChildStatusIssues), so
// the child's row runs now rather than at the next sweep: a held row takes no lease and its lane
// exits with nothing due, and nothing else wakes it but a drop of the issue's status writes, whose
// commit wakes the same lanes (projectRecords.DropStatusWrites). It reads once the finish has
// committed, so a child row committed before the read is woken here, and one committed after it is
// listed by its own lane against a board that no longer holds row. A read that fails is logged and
// the sweep wakes the lane within sweepInterval. While no lane runs (RunOnce) nothing is read: a
// wake would reach none.
func (r *outbox) wakeWaitingChildren(ctx context.Context, row record.OutboxRow) {
	if row.Kind != record.OutboxKindDispatchStatus {
		return
	}
	r.mu.Lock()
	running := r.running
	r.mu.Unlock()
	if !running {
		return
	}
	var children []string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		children, err = record.WaitingChildStatusIssues(ctx, tx, row.Issue)
		return err
	}); err != nil {
		if ctx.Err() == nil {
			r.log.Warn("outbox could not read the status rows held behind a finished status row of their parent; the sweep wakes their lanes",
				"row", row.ID, "issue", row.Issue, "error", err)
		}
		return
	}
	for _, child := range children {
		r.wake(child, record.OutboxKindDispatchStatus)
	}
}

// finishRefused finishes a row whose failure no retry repairs (permanentRefusal), its follow-up in
// the same transaction and only while the row's lease still holds (FinishLeasedOutbox), so a worker
// whose lease expired commits nothing beside the one that holds the row now.
//
// A status row Dispatch refused finishes so it no longer holds its issue's later writes back. Its
// reason and its status are two writes, and the one the issue's lifecycle stands on is the
// status, so a reason Dispatch refuses for good no longer costs the issue its status: the
// executor writes the status after that refusal and carries the refusal back with the writes
// that stand (statusWriteFailure), and the row only reaches this finish once the status stands
// or Dispatch refused the status itself. Dispatch merely failing the status write is no refusal,
// so the row retries on its own backoff and nothing here runs. A refusal of a counting row's
// status is told in the fact that takes back its counts (settleMoved). That undo may have
// dropped the row, so FinishOutbox accepts a missing row. Every other refused status row
// queues its notice here, including a reason-only refusal.
//
// A message row Dispatch refused tells the architect that owns the issue (noticeArchitect)
// what was not posted and Dispatch's own refusal (messagePostRefused), since the message is the
// daemon's only word on the issue for what it carries. A hook prompt that ends undelivered
// (keptRoleMessageEnded) is named in the message on the issue for its role's undelivered
// prompts, one held for an hour from the first of them (tellHookPromptUndelivered), since their
// words reach no session otherwise. An issue's branch row GitHub refused for good records the
// refusal as its issue's refusal of its generation (record.Store.RefuseBranch), which the state
// names, and tells the owning architect (branchRefusedNotice) only where that record is new: a
// second refused row of the generation, and one run again after a restart, tell nobody. Each of
// those rows is written in the finish's own transaction. Its commit hook wakes the notice's lane
// (projectRecords, store.OnCommit), so the notice is published without a sweep. The status
// refusal notice checks the row's lease and fence under the fact lock (statusRefusalTold).
// Each line says the refusal as the row and the notice keep it (storetext.FarSideError);
// settle logged it whole.
func (r *outbox) finishRefused(ctx context.Context, row record.OutboxRow, cause error) error {
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	kept := storetext.FarSideError(cause.Error())
	// follow is what the transaction does beside the finish, handed the transaction's ctx, and told
	// the line logged once it commits, as its hook.
	var follow func(context.Context, pgx.Tx) error
	var told func()
	// finish ends the row while the run's lease still holds it, and fails where it does not, so no
	// follow-up commits beside the worker that holds the row now.
	finish := r.records.FinishLeasedOutbox
	switch value := payload.(type) {
	case record.StatusWrite:
		refusal, _ := dispatch.PermanentRefusal(cause)
		r.log.Error("outbox status write refused by Dispatch and dropped; the issue's later writes go on",
			"row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code, "error", kept)
		if value.CountsStatus() && !statusWritesOf(cause).status {
			// settleMoved already handled the notice and may have dropped this row.
			finish = r.records.FinishOutbox
		} else {
			tell := r.statusRefusalTold(row, value, cause)
			follow = func(ctx context.Context, tx pgx.Tx) error {
				// This finish runs outside ApplyFact.
				if err := intake.SerializeFacts(ctx, tx); err != nil {
					return err
				}
				return tell(ctx, tx)
			}
		}
	case record.MessagePost:
		follow = func(ctx context.Context, tx pgx.Tx) error {
			return record.EnqueueFenced(ctx, tx, r.records, row.Issue, messagePostRefused(row.Issue, value, cause), r.now().UTC())
		}
		told = func() {
			r.log.Error("outbox Dispatch message refused and dropped; its architect is told", "row", row.ID, "issue", row.Issue, "error", kept)
		}
	case record.ClaimRelease:
		// Nobody is told: the claim stands where it was, which is the state the daemon would
		// have left behind had the row never run. The line is what says the row ended, since
		// without it a 404 — an issue Dispatch no longer has — would end it in silence. The
		// issue's record says why the claim stands (refused), so a role reading it learns that
		// without the log; it names the holder whose release Dispatch refused
		// (claimReleaseFailure), and none for a read Dispatch refused, which named none.
		refusal, _ := dispatch.PermanentRefusal(cause)
		holder := ""
		var failure *claimReleaseFailure
		if errors.As(cause, &failure) {
			holder = failure.holder
		}
		follow = func(ctx context.Context, tx pgx.Tx) error {
			return r.recordClaimLeft(ctx, tx, row.Issue, holder, record.ClaimLeftRefused)
		}
		told = func() {
			r.log.Warn("outbox claim release refused by Dispatch and dropped", "row", row.ID, "issue", row.Issue,
				"status", refusal.Status, "code", refusal.Code, "error", kept)
		}
	case record.DesignGatesPublish:
		// Nobody is told: the one refusal that ends this row is an issue Dispatch does not know
		// (permanentRefusal, ISSUE_NOT_FOUND), and no architect of such an issue is there to
		// hear it. The line is what says this run ended, since without it the end would be
		// silent, and it names what Dispatch is left holding: whatever set it last took for
		// that issue, which its write advice goes on reading. A newer set a gate change queued
		// while this run held the row is not ended with it: the finish frees the row for that set
		// (record's finishLease) rather than deleting it.
		refusal, _ := dispatch.PermanentRefusal(cause)
		told = func() {
			r.log.Warn("outbox design-gates publish refused by Dispatch and its run ended; the set Dispatch holds for the issue is the last one it took, and a gate change queued during the run runs the row again",
				"row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code, "error", kept)
		}
	case record.RoleHoldersPublish:
		// Nobody is told, and the line is what says the run ended. Two refusals end it
		// (permanentRefusal): an issue Dispatch does not know, a WARN, since nothing of this
		// daemon is wrong; and a 400 that refuses the set, an ERROR, since this daemon read a set
		// from its own claims that Dispatch will never take. The issue's next ready, end or other
		// change of a claim queues a fresh publication of the set (roleHoldersChanged, the
		// store's putClaim); one that came while this run held the row is not ended with it, since
		// the finish frees the row for that change (record's finishLease) rather than deleting it.
		// permanentRefusal ended the run only on a coded *dispatch.Error, so refusal is set.
		var refusal *dispatch.Error
		errors.As(cause, &refusal)
		log := r.log.Warn
		if refusal.Status == http.StatusBadRequest {
			log = r.log.Error
		}
		told = func() {
			log("outbox role-holders publish refused by Dispatch and its run ended; the set Dispatch holds for the issue is the last one it took; a change of a claim on the issue queued during the run runs the row again, and the next ready or end of one queues it again",
				"row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code, "error", kept)
		}
	case record.StateChange, record.StateAdmission, record.StateBoot:
		// Nobody is told, and the line is what says the event is lost. The row is finished so it
		// no longer holds the project's later state events behind it, and any row that rode beside
		// it in the refused message goes out as the next one, whose first sequence is one above
		// this row's. Dispatch finds the gap the row leaves, and the row's events reach Dispatch at
		// its next whole read of the project. Dispatch makes that read at the gap, or, when its
		// last read of the project is less than a minute old, when that minute ends: the message
		// that found the gap goes back to the stream with a delay of the time left, and its
		// redelivery makes the read (ReadRetryAfter in packages/envoy's legion intake).
		told = func() {
			r.log.Error("outbox state event refused by the listener and dropped; its events reach Dispatch at the next whole read of the project",
				"row", row.ID, "project", row.Issue, "seq", row.StateSeq, "kind", row.Kind, "error", cause)
		}
	case record.StepRecord:
		// Nobody is told: no architect can change an issue Dispatch does not have, a body it will
		// never take, a writer its route refuses or an id of another issue, and the work the
		// record is of went on without it. The line stands for two refusals. Where Dispatch
		// refused the record's own write, the line is what says the record is not in Dispatch,
		// since nothing else would. Where it refused the variant's write after it took the record
		// (publishStepExperiment), the record stays in Dispatch with no variant. The line's error
		// tells the two apart: only the variant's names "write the variant of the step record".
		told = r.recordDropped(row, "step", value.ID, cause)
	case record.PlanRecord:
		// Nobody is told, for the step record's reasons: the plan is history of a run that went
		// on without it, and the line is what says Dispatch does not hold it.
		told = r.recordDropped(row, "plan", value.ID, cause)
	case record.HookPrompt:
		// The issue is told, since the prompt's words reach nobody otherwise, in one message for
		// each role and each hour (tellHookPromptUndelivered): the first prompt of the role that
		// ends undelivered writes a message held to the end of hookPromptMessageWindow, and every
		// later one of that role on the issue that ends before then is added to it, so a role that
		// is not coming posts one message an hour rather than one per prompt. The prompt that
		// opens the message also tells the issue's architect, once a message. The message row and
		// the notice are written in the finish's own transaction, so the prompt ends and the
		// message names it together, or neither.
		// permanentRefusal ended a hook prompt's row only on a *keptRoleMessageUndelivered, so
		// undelivered is set.
		var undelivered *keptRoleMessageUndelivered
		errors.As(cause, &undelivered)
		var posts time.Time
		follow = func(ctx context.Context, tx pgx.Tx) error {
			var err error
			posts, err = r.tellHookPromptUndelivered(ctx, tx, row.Issue, value, undelivered.why)
			return err
		}
		told = func() {
			r.log.Warn("outbox hook prompt finished undelivered; the issue's message names it", "row", row.ID, "issue", row.Issue,
				"hook", value.Hook, "role", value.Role, "message_posts_at", posts, "error", kept)
		}
	case record.IssueBranch:
		kind, _ := ghbranch.PermanentRefusal(cause)
		refusal := record.BranchRefusal{Issue: row.Issue, Generation: value.Generation, Row: row.ID, Write: record.BranchWriteCreate,
			Kind: string(kind), Reason: kept, RefusedAt: r.now().UTC()}
		if value.From != nil {
			refusal.Write = record.BranchWriteMove
		}
		var first bool
		follow = func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if first, err = r.records.RefuseBranch(ctx, tx, refusal); err != nil || !first {
				return err
			}
			// The notice names the run and the phase entry the issue stands at (record.Fence), as
			// every notice row does.
			return record.EnqueueFenced(ctx, tx, r.records, row.Issue, branchRefusedNotice(refusal), r.now().UTC())
		}
		told = func() {
			r.log.Error("outbox issue branch refused for good and dropped, and its architect is told once a generation",
				"row", row.ID, "issue", row.Issue, "write", refusal.Write, "refusal", refusal.Kind, "told", first, "error", kept)
		}
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if follow != nil {
			if err := follow(ctx, tx); err != nil {
				return err
			}
		}
		if err := finish(ctx, tx, row.ID, row.LeaseToken); err != nil {
			return err
		}
		if told != nil {
			store.OnCommit(ctx, told)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
	}
	r.wakeWaitingChildren(ctx, row)
	return nil
}

// recordDropped is the one line that says Dispatch refused a record of the record lane for good
// and its row dropped it: kind is the record's kind, step or plan, which names the record in the
// message and is the log key its id goes under. The refusal is read as Dispatch's own error, not
// through dispatch.PermanentRefusal, which answers nothing for a 403 such as STEP_WRITER;
// recordRefused ended the row only on a *dispatch.Error, so the refusal is set.
func (r *outbox) recordDropped(row record.OutboxRow, kind, id string, cause error) func() {
	var refusal *dispatch.Error
	errors.As(cause, &refusal)
	return func() {
		r.log.Warn("outbox "+kind+" record refused by Dispatch and dropped", "row", row.ID, "issue", row.Issue,
			kind, id, "status", refusal.Status, "code", refusal.Code, "error", cause)
	}
}

// messageRefusedPreview is how much of a refused message's first line its notice quotes: enough to
// know which message it was, short enough that the notice is one readable paragraph whatever the
// message was.
const messageRefusedPreview = 200

// messagePostRefused is the architect's notice of a Dispatch message the daemon could not post:
// Dispatch refused the body the way it would refuse every attempt (dispatch.PermanentRefusal), a
// block over its own bound among them, so the row is finished and the message is on no issue.
// Nothing else would tell anyone, since the message is the daemon's only word on the issue for
// what it carries. The reason names the issue, how long the message is, its first line (a READY
// packet opens with its own `READY #<n> at <sha>` line) and Dispatch's own refusal, bounded as a
// far side's error text is (storetext.FarSideError).
func messagePostRefused(issue string, payload record.MessagePost, cause error) record.Notice {
	return record.Notice{Kind: "message-refused", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("Dispatch refused the message Legion was posting on %s, so it is on no issue and the daemon will not post it again. The message is %d characters and begins %q. Dispatch answered: %s",
			issue, utf8.RuneCountInString(payload.Body), refusedPreview(payload.Body), storetext.FarSideError(cause.Error()))}
}

// refusedPreview is the first line of a body a notice quotes, cut to messageRefusedPreview.
func refusedPreview(body string) string {
	first, _, _ := strings.Cut(body, "\n")
	if runes := []rune(first); len(runes) > messageRefusedPreview {
		return string(runes[:messageRefusedPreview]) + "…"
	}
	return first
}

// statusWrites is which of a status row's two writes — the reason posted beside the status, and
// the status itself — stand when the row's run ends. Only that run knows: nothing the finish can
// read afterwards holds it, since the reason is one message among the issue's and the status
// Dispatch holds says nothing about which write set it. The architect's notice asks something
// else of the architect in each outcome (statusWriteRefused), so a run that ends with a refusal
// carries both facts back on it (statusWriteFailure).
type statusWrites struct {
	// status is whether the status this row writes is the status Dispatch holds. A row whose
	// reason Dispatch refused for good writes the status all the same and counts it set, and so
	// does a run that finds the issue already at that status: either way no status write of this
	// row's is left to make.
	status bool
	// reason is whether the reason the row posts beside the status is on the issue. It is false
	// for a row that carries no reason, whose notice says nothing of one.
	reason bool
}

// statusWriteFailure is the failure that ended a status row's run, carried back by status()
// together with the writes that stand (statusWrites). permanentRefusal reads Dispatch's own
// refusal through it, so a refusal is finished as any permanent refusal is and anything else
// retries, both exactly as they would without the wrapper. A failure before either write — the
// issue read that opens the run — is returned as it is, and finishRefused reads it as a run
// whose writes both still stand to be made.
type statusWriteFailure struct {
	err   error
	wrote statusWrites
}

func (e *statusWriteFailure) Error() string { return e.err.Error() }

func (e *statusWriteFailure) Unwrap() error { return e.err }

// statusWritesOf is which of a status row's two writes stand by err, the failure that ended its
// run (statusWriteFailure): a refusal for good of the reason alone left the status set all the
// same, since the executor wrote the status after that refusal, and every other refusal for good
// left the status unwritten. A cause carrying none ended the run before either write — the issue
// read that opens it — and leaves both still to be made.
func statusWritesOf(err error) statusWrites {
	var failure *statusWriteFailure
	if errors.As(err, &failure) {
		return failure.wrote
	}
	return statusWrites{}
}

// statusWriteRefused is the architect's notice of a status row Dispatch refused: what it refused,
// and which of the row's two writes stand (wrote, which finishRefused reads off the failure).
// Each outcome leaves the architect something else to do. A reason refused beside a status that
// is set leaves the daemon's only word on why the issue ended on no issue, so the notice says how
// long that reason was and how it began, and the architect posts what a person still needs
// itself. If Dispatch refused the status, settleMoved takes back counts that still stand for
// counting rows. For other rows the issue and record disagree, and the architect must settle
// that. The reason may have posted already and must not be posted twice.
func statusWriteRefused(issue string, payload record.StatusWrite, cause error, wrote statusWrites) record.Notice {
	told := fmt.Sprintf("Dispatch refused a write Legion was making on %s and the daemon will not make it again. Dispatch answered: %s.", issue, storetext.FarSideError(cause.Error()))
	switch {
	case wrote.status:
		told += fmt.Sprintf(" The status %s was set on the issue all the same.", payload.Status)
	case payload.CountsStatus():
		told += fmt.Sprintf(" The status %s is not set. The daemon had counted it on the issue and takes back each count from the write that still stands where the write put it, on the issue and on any issues the option moved. Each takes again the status Dispatch shows of it. Ask for the write again if it is still wanted.", payload.Status)
	default:
		told += fmt.Sprintf(" The status %s is not set, so the issue keeps the status it has while the daemon's own record reads %s: the two disagree, and settling that is yours — ask a person with `dispatch ask` to set the status on the issue.",
			payload.Status, payload.Status)
	}
	if payload.Reason != "" {
		if wrote.reason {
			told += " The reason the write posts beside the status is on the issue already, so no one need post it again."
		} else {
			told += fmt.Sprintf(" The reason the write posts beside the status is on no issue. It is %d characters and begins %q; post what a person still needs yourself.",
				utf8.RuneCountInString(payload.Reason), refusedPreview(payload.Reason))
		}
	}
	return record.Notice{Kind: "message-refused", Role: claim.RoleArchitect, Reason: told}
}

// statusRefusalTold queues a permanent refusal notice to the caller or architect only while the
// row still holds its lease. A daemon-owned row must also still stand at its
// fence. finishRefused and settleMoved call this under the fact lock, before
// the count settlement can move the fence.
func (r *outbox) statusRefusalTold(row record.OutboxRow, payload record.StatusWrite, cause error) intake.FactFollow {
	wrote := statusWritesOf(cause)
	return func(ctx context.Context, tx pgx.Tx) error {
		told, err := workflow.EnqueueStatusRefusalNotice(ctx, tx, r.records, row, payload, statusWriteRefused(row.Issue, payload, cause, wrote), r.now)
		if err != nil || !told {
			return err
		}
		line := "outbox status write refused by Dispatch; its architect is told what the issue holds now"
		if payload.CallFenced() && payload.Controller {
			line = "outbox status write refused by Dispatch; its controller is told what the issue holds now"
		}
		store.OnCommit(ctx, func() {
			r.log.Error(line,
				"row", row.ID, "issue", row.Issue, "status", payload.Status,
				"status_set", wrote.status, "reason_posted", wrote.reason, "error", storetext.FarSideError(cause.Error()))
		})
		return nil
	}
}

// retry returns row to the outbox, due again after its backoff, or after the wait GitHub asks for
// when cause carries GitHub's rate limit and asks for longer, or at the moment cause names when it
// is a wait that knows when it ends (wait.Until) and that moment is still ahead: a production
// check's look that began before a pause ended names its bound, and the row runs again then rather
// than climbing its backoff for days. A named moment already past is the backoff's. A wait on the
// issue's open production check (checkOwed) is written under a lock on the check
// (retryAfterCheck), and falls back to the backoff where the check has closed since the run read
// it.
func (r *outbox) retry(ctx context.Context, row record.OutboxRow, cause error) error {
	now := r.now().UTC()
	delay := record.RetryBackoff(row.Attempts)
	if after, _ := githubrest.RetryAfter(cause); after > delay {
		delay = after
	}
	nextAt := now.Add(delay)
	at, waits := wait.UntilAt(cause)
	if !waits || !at.After(now) {
		return r.retryAt(ctx, row, nextAt, cause)
	}
	r.log.Debug("outbox row waits until", "row", row.ID, "kind", row.Kind, "issue", row.Issue, "until", at.UTC())
	var owed checkOwed
	if errors.As(cause, &owed) {
		return r.retryAfterCheck(ctx, row, owed.issue, at.UTC(), nextAt, cause)
	}
	return r.retryAt(ctx, row, at.UTC(), cause)
}

// retryAfterCheck returns row, which waits on issue's open production check until at, to the
// outbox in one transaction that reads the check under a share lock on its row
// (record.Store.RetryOutboxAfterCheck): due at at while the check stands open, and at otherwise,
// the row's backoff, once it has closed. The run read the check in a transaction of its own, so a
// close could commit between that read and this write. A close that committed first is read here,
// so the row does not wait for the bound of a check already closed; and a close not yet committed
// writes the check's row, which waits for this transaction, so the close's making the row due
// (the workflow's rearmRetentionEnd) lands after this write rather than under it.
func (r *outbox) retryAfterCheck(ctx context.Context, row record.OutboxRow, issue string, at, otherwise time.Time, cause error) error {
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.RetryOutboxAfterCheck(ctx, tx, row.ID, row.LeaseToken, issue, at, otherwise, cause.Error())
	}); err != nil {
		return fmt.Errorf("retry outbox row %d: %w", row.ID, err)
	}
	return nil
}

// retryAt returns row to the outbox, due again at nextAt, with cause as its last error. The row
// keeps cause's text as record.Store.RetryOutbox stores it (storetext.FarSideError). The whole
// text is logged where the failed attempt is settled (settle), not here: a deferral behind
// another row's GitHub rate limit, the one other caller (outbox_lanes.go), made no attempt, and
// the error its cause wraps is the limited row's own, which that row's settle logged. A cause that
// is a wait for the issue's pod (runtime.ErrAwaitsPodUpdate, roleWaitsForItsPod) hands the store
// now by the outbox's clock, which the row keeps as the moment its wait began; any other cause
// hands none, and the store clears the wait (record.Store.RetryOutbox).
func (r *outbox) retryAt(ctx context.Context, row record.OutboxRow, nextAt time.Time, cause error) error {
	var awaitsPodAt *time.Time
	if errors.Is(cause, runtime.ErrAwaitsPodUpdate) {
		now := r.now().UTC()
		awaitsPodAt = &now
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, nextAt, cause.Error(), awaitsPodAt)
	}); err != nil {
		return fmt.Errorf("retry outbox row %d: %w", row.ID, err)
	}
	return nil
}

// rateLimit is a GitHub rate limit a row met: the row, its error, and when the limit ends.
type rateLimit struct {
	row   int64
	err   error
	until time.Time
}

// githubBudgets is the GitHub budgets a row of each kind spends, as the implement App: its REST
// calls (an issue branch's create, a task branch's create and merges) the REST core's, and every
// call GitHub's secondary limit. A row of a kind it does not name is never deferred for a limit
// another row met, and every such kind but two calls no GitHub API. The two are the rows that
// read one pull request, the merge-queue read (record.MergeQueueRead, mergeQueueRead) and the
// second read of a conflicting head (record.ConflictConfirm, conflictConfirm), which stay out of
// this map on purpose: a deferral is a retry, which spends one of the read's
// mergeStateLadderReads attempts with no read made. A read GitHub refuses for its rate limit is a
// failed read instead, and the next read waits for the longer of the runtime's wait and GitHub's
// Retry-After. The read of the base's rules either makes on a conflicting answer (readBaseRules)
// is no exception: a rate limit there reads as rules the daemon could not read. The move of a next
// change's branch is GraphQL (ghbranch.Reset), and its budget is left out too: it is one call of a
// row that runs once per change, and GitHub's limit on it fails that row, whose retry waits for
// GitHub's Retry-After. The merge read of an older issue's merge (record.MergeRead, mergeRead) is
// in the map: it counts its attempts in its own progress, so a deferral spends none, and a later
// shared rate-limit deadline holds it.
var githubBudgets = map[record.OutboxKind][]githubrest.Budget{
	record.OutboxKindIssueBranch: {githubrest.BudgetCore, githubrest.BudgetSecondary},
	record.OutboxKindTaskBranch:  {githubrest.BudgetCore, githubrest.BudgetSecondary},
	record.OutboxKindMergeRead:   {githubrest.BudgetCore, githubrest.BudgetSecondary},
}

// standingLimit is the limit in limits, among the budgets a row of kind spends, that still stands
// at now and ends last, and whether there is one: that row would meet a limit until then.
func standingLimit(limits map[githubrest.Budget]rateLimit, kind record.OutboxKind, now time.Time) (rateLimit, bool) {
	var latest rateLimit
	for _, budget := range githubBudgets[kind] {
		if limit, ok := limits[budget]; ok && limit.until.After(now) && limit.until.After(latest.until) {
			latest = limit
		}
	}
	return latest, !latest.until.IsZero()
}

// permanentRefusal is a row's failure no retry repairs, so the row is finished with its follow-up
// (finishRefused) rather than retried: a Dispatch status write or message post Dispatch refuses
// the same way every time (dispatch.PermanentRefusal) — a refused status would hold every later
// status of its issue behind it, and a refused post, a block over Dispatch's own bound among
// them, would retry on its backoff for ever and tell nobody. A claim release is the shared
// Dispatch rule whole: its executor answers both of Dispatch's 409s as waits of its own before
// this is reached (claimHeldWait, claimContendedWait), and each wraps no *dispatch.Error on
// purpose, because this is computed before settle tests wait.ErrWaiting and a wait that let the
// refusal through here would be finished rather than retried. A 404, and every other coded 4xx,
// stay permanent and end the row. A step record and a plan record end on exactly the refusals
// their routes make for good (recordRefused), so a credential answer retries. The router's 404 of a
// Dispatch that has no route for a record's or the role holders' write never reaches this: execute
// makes it a wait (waitsForTheRoute), which wraps nothing of it. For every other kind it is the
// coded 404 it says. An issue's branch row ends on GitHub's refusal of its create or its move that
// the same write meets again (ghbranch.PermanentRefusal), since it would otherwise retry for ever
// and tell nobody, while every start of its issue's roles waits behind it.
func permanentRefusal(row record.OutboxRow, err error) bool {
	switch row.Kind {
	case record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage, record.OutboxKindClaimRelease:
		_, permanent := dispatch.PermanentRefusal(err)
		return permanent
	case record.OutboxKindIssueBranch:
		// Permanent where GitHub, or the deployment's rules, refused the write in a way a retry
		// meets again (ghbranch.PermanentRefusal).
		_, permanent := ghbranch.PermanentRefusal(err)
		return permanent
	case record.OutboxKindDesignGatesPublish:
		// Permanent on the route's own 404 ISSUE_NOT_FOUND alone: an issue Dispatch does not know
		// is one it will not know on the retry either, and nothing an operator does here would
		// land that set. dispatch.PermanentRefusal is deliberately not used, because it calls
		// every coded 4xx permanent, which would end every publication against a Dispatch older
		// than the route: that server's router answers the unknown path 404 under the code
		// NOT_FOUND, a coded refusal that is not this one. It, a 5xx and a transport failure all
		// end on their own, and the set is sent again when they do.
		var refusal *dispatch.Error
		return errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound
	case record.OutboxKindRoleHoldersPublish:
		// The design-gates rule, and a 400 that carries Dispatch's code besides: the route refuses
		// a set it will never store (INVALID_ROLE_HOLDER), and the set is read from the same claims
		// on the retry, so a retry would send it for as long as the issue lives. A 400 with no code
		// is from whatever stands in front of Dispatch, and it is retried as an outage.
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Code == "" {
			return false
		}
		return refusal.Status == http.StatusBadRequest || (refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound)
	case record.OutboxKindStateChange, record.OutboxKindStateAdmission, record.OutboxKindStateBoot:
		// Permanent where the listener answers the same message the same way however often it is
		// sent: its own NATS grant denies the subject (notify.ErrPublishDenied), which ends a
		// notice too, or it refuses the message itself, a field, the topic or a size NATS does not
		// take (notify.ErrMessageRefused). The state lane publishes in sequence order
		// (record.LaneState), so such a row would hold every later state event of the project
		// behind it for ever. Every other failure — the listener, NATS or the stream down or full,
		// a bearer the listener does not take — ends with an outage or an operator's repair, and
		// the row retries on its backoff, keeping its sequence.
		var denied notify.ErrPublishDenied
		var refused notify.ErrMessageRefused
		return errors.As(err, &denied) || errors.As(err, &refused)
	case record.OutboxKindStepRecord, record.OutboxKindPlanRecord:
		return recordRefused(err)
	case record.OutboxKindHookPrompt:
		// A prompt whose role will not hold its topic in time (keptRoleMessageEnded): a retry
		// meets the same answer, and the finish posts the message on the issue that says so.
		var undelivered *keptRoleMessageUndelivered
		return errors.As(err, &undelivered)
	default:
		return false
	}
}

// routineWait is a wait nobody has to act on for Legion (routineWaiting): a Dispatch claim release
// waiting on the claim's holder or on a contended answer (claimHeldWait, claimContendedWait),
// which the hour claimReleaseWait caps rather than an operator, a delivery row waiting for a
// launch the wake pacing parked (parkedWait), which that launch's turn ends, a role message a
// pause held waiting for the role a pause stopped to hold its topic (roleMessage's wait on
// notify.ErrNoHolder), which the role's return or an end of its debt ends (heldMessageOwed), a
// next change's start waiting for the head its last pull request merged (mergedHeadWait), of which
// the owning architect is told once and which a merge the record takes or GitHub's answer ends,
// and a notice held for an owning architect that is coming (noticeAnswered, architectComing),
// which the queued start that brings the architect back ends.
func routineWait(err error) bool {
	var routine interface{ Routine() bool }
	return errors.As(err, &routine) && routine.Routine()
}

// routineWaiting is a wait that is routine (routineWait), so every attempt of its row stays at
// debug after the first rather than turning into a warning from the seventh (waitWarnAttempts),
// however long the wait lasts. err is the wait itself (wait.Errorf, or wait.Until for a wait that
// names its moment, as parkedWait's does), which it unwraps to, so settle still reads the row as
// waiting (wait.ErrWaiting) and retries it on its backoff, or at that moment (wait.UntilAt).
type routineWaiting struct{ err error }

func (w routineWaiting) Error() string { return w.err.Error() }

func (w routineWaiting) Unwrap() error { return w.err }

func (routineWaiting) Routine() bool { return true }

// execute runs one row, and is the one place each row's run passes, so the rule for a Dispatch
// that has no route for a write is here: its router's 404 (dispatch.NoRoute), which a Dispatch
// older than the route answers and so does the older build while a release rolls out, so no
// handler ran. For a row whose route a Dispatch may not serve yet (waitsForTheRoute) that answer
// is a wait, not a failure, so the daemon and Dispatch deploy in either order: the row runs again
// on its backoff and is logged as a wait is (settle), INFO at its first run, DEBUG after, and WARN
// from waitWarnAttempts on, about two minutes after the first run, once a minute at the backoff's
// cap; a status row's wait is routine (routineWaiting), so it logs once, at its first run. The
// wait wraps nothing of Dispatch's refusal, as the claim release's waits do (claimHeldWait), so no
// reading of permanentRefusal can end the row on it. Every other answer, and that answer for
// every other row, is decided as its executor and permanentRefusal decide it.
func (r *outbox) execute(ctx context.Context, row record.OutboxRow) error {
	err := r.run(ctx, row)
	if dispatch.NoRoute(err) && waitsForTheRoute(row) {
		waiting := wait.Errorf("outbox row %d (%s) of %s waits for a Dispatch that serves the route: %v", row.ID, row.Kind, row.Issue, err)
		if row.Kind == record.OutboxKindDispatchStatus {
			return routineWaiting{err: waiting}
		}
		return waiting
	}
	return err
}

// waitsForTheRoute is whether row's write waits for a Dispatch that has no route for it, which
// treats the router's 404 as a wait during a rollout: the records of the record lane (a step's
// start and end, a retro's rating and a run's plan), the role holders' publication, the project
// controller's publication, and a status write with an option of the status-change route
// (record.StatusWrite.HasOption; decision 6 of dispatch://INFRA-4730), whose routes came after the
// Dispatch a daemon may meet. A waiting status row holds its issue's later status rows behind it
// on the board lane, so a later plain write cannot overtake the write that waits for the route;
// the rollout order of dispatch://INFRA-3320 serves the route before this release, so the wait
// lasts only while an older Dispatch still answers. Every other row's route stands on every
// Dispatch it is sent to, so that answer there means a dispatch_url that reaches no such Dispatch,
// and it is the refusal it says: a status write with no option, a message post and a claim
// release end on it with their follow-ups (dispatch.PermanentRefusal); the gated steps' and the
// design gates' publications retry it as a failure.
func waitsForTheRoute(row record.OutboxRow) bool {
	if record.LaneOf(row.Kind) == record.LaneRecord || row.Kind == record.OutboxKindRoleHoldersPublish ||
		row.Kind == record.OutboxKindProjectControllerPublish {
		return true
	}
	if row.Kind != record.OutboxKindDispatchStatus {
		return false
	}
	payload, err := record.DecodeOutboxPayload(row)
	write, ok := payload.(record.StatusWrite)
	return err == nil && ok && write.HasOption()
}

// run is the executor of row's kind. An effect whose executor follows no protocol of its own
// across its run — a write to Dispatch, a message to a role, a seed, the branch, a production
// check's row — is checked against its issue's fence first (outlived, fencedHere): a late one of
// an earlier run or phase entry finishes there without acting. A late merge-forward ask acts no
// more than any other late row, but it ends through the ask's own end, which the ready of the
// asked role leaves the ask to (lateMergeForwardAsk). The notice, the supervise stops, the pod's
// suspension, workspace check and release check theirs where they act, each in its executor.
// A status write then settles the counts it made (settleMoved).
func (r *outbox) run(ctx context.Context, row record.OutboxRow) error {
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	var settled bool
	err = r.runPayload(ctx, row, payload, &settled)
	if settled && err == nil {
		return nil
	}
	if write, ok := payload.(record.StatusWrite); ok && write.CountsStatus() {
		return r.settleMoved(ctx, row, write, err)
	}
	return err
}

// errLateStatusWrite is an executor result, not a Dispatch refusal or retry.
var errLateStatusWrite = errors.New("status write's run or entry changed before send")

// settleMoved settles the counts owned by a status row when the run does not need a retry.
// An outbox with no store settles nothing. A late row that never sent its request gives back
// only the counts it still owns (MovedSettled.Unsent). It makes no Dispatch read and does
// not restore the run or phase entry at which the row was queued.
//
// At other ends, a tracked row settles every count from Dispatch's exact answer or a fresh
// read. A refusal can include committed steps. Legacy rows without owners still use the
// boundary comparison for any moved issues.
//
// A permanent refusal of the status also settles the named issue before the moved issues,
// even when the row has no option. The fact reads the row's status and fence before the row
// finishes, and tells the caller or architect while its lease and fence are current
// (statusRefusalTold). The leave may drop the row, so finishRefused can find it gone.
// A parent-rule refusal already settled both sets of counts in its own fact and needs no read.
//
// If a settle read fails, the row retries. A sent attempt reuses its saved key and body.
// The settle's fact ID prevents a second undo if the settle committed but the row did not
// finish. The records a drop already settled do not change again (DropStatusWrites).
func (r *outbox) settleMoved(ctx context.Context, row record.OutboxRow, write record.StatusWrite, err error) error {
	if r.pool == nil {
		if errors.Is(err, errLateStatusWrite) {
			return nil
		}
		return err
	}
	if errors.Is(err, errLateStatusWrite) {
		fact := intake.MovedSettled{Issue: row.Issue, Row: row.ID, Unsent: true}
		_, err := intake.ApplyFact(ctx, r.pool, "outbox", movedSettledFactID(row), fact, r.handlers...)
		return err
	}
	if err != nil && (!permanentRefusal(row, err) || write.HasOption() && dispatch.NoRoute(err)) {
		return err
	}
	kept := err == nil || statusWritesOf(err).status
	if write.Moved == nil && kept && !write.UnlinkChildren && !write.TracksCount {
		return err
	}
	refusedID, settledID := parentRuleFactID(row), movedSettledFactID(row)
	applied, appliedErr := intake.Applied(ctx, r.pool, "outbox", []string{refusedID, settledID})
	if appliedErr != nil {
		return fmt.Errorf("read whether outbox row %d of %s settled: %w", row.ID, row.Issue, appliedErr)
	}
	if applied[refusedID] || applied[settledID] {
		return err
	}
	if kept && write.TracksCount {
		// Accepted replies, even without an issue, and matching no-ops settled above.
		// This row found nothing it could write. Its last read may show another actor's
		// move; only the event can tell the workflow whether to take that move.
		var moved []record.MovedStatus
		if write.Moved != nil {
			moved = *write.Moved
		}
		fact := intake.MovedSettled{Issue: row.Issue, Row: row.ID, Undo: moved, Kept: true, Unwritten: true}
		if _, applyErr := intake.ApplyFact(ctx, r.pool, "outbox", settledID, fact, r.handlers...); applyErr != nil {
			return fmt.Errorf("release the counts of unwritten status row %d of %s: %w", row.ID, row.Issue, applyErr)
		}
		return err
	}
	var refusal *dispatch.Error
	var entries []dispatch.StatusChangeEntry
	if errors.As(err, &refusal) {
		entries = refusal.Changed
	}
	if settleErr := r.settleCounts(ctx, row, write, entries, kept, err); settleErr != nil {
		return settleErr
	}
	return err
}

// settleCounts applies the exact answer to every tracked count in one fact.
func (r *outbox) settleCounts(ctx context.Context, row record.OutboxRow, write record.StatusWrite, entries []dispatch.StatusChangeEntry, kept bool, cause error) error {
	return r.settleCountAnswers(ctx, row, write, statusEntryIssues(entries), kept, cause)
}

func (r *outbox) settleCountAnswers(ctx context.Context, row record.OutboxRow, write record.StatusWrite, answers map[string]*dispatch.Issue, kept bool, cause error) error {
	var shown []record.StatusObservation
	if write.TracksCount {
		var err error
		// A kept plain write skips the wait here: its PATCH reply was already
		// handled, or finishPlainStatus or applyOwnStatus waited for its read.
		// Option writes and refusals can still need to wait for their reads.
		shown, err = r.statusAnswers(ctx, row, write, answers, write.HasOption() || !kept)
		if err != nil {
			return err
		}
	}
	var detached []string
	if kept && write.UnlinkChildren {
		var err error
		detached, err = r.detachedGateIssues(ctx, row, answers)
		if err != nil {
			return err
		}
	}
	var moved, undo []record.MovedStatus
	if write.Moved != nil && !write.TracksCount {
		moved = *write.Moved
		var readErr error
		if undo, readErr = r.movedToUndo(ctx, row, moved); readErr != nil {
			return readErr
		}
	}
	if len(shown) > 0 || len(undo) > 0 || !kept || write.UnlinkChildren {
		fact := intake.MovedSettled{Issue: row.Issue, Row: row.ID, Undo: undo, Shown: shown, Detached: detached, Kept: kept}
		handlers := r.handlers
		if !kept {
			// Check the fence before the settle can change it by returning the issue to work.
			handlers = append([]intake.Handler{r.statusRefusalTold(row, write, cause)}, r.handlers...)
		}
		if _, applyErr := intake.ApplyFact(ctx, r.pool, "outbox", movedSettledFactID(row), fact, handlers...); applyErr != nil {
			return fmt.Errorf("settle the counts of status row %d of %s: %w", row.ID, row.Issue, applyErr)
		}
	}
	return nil
}

// statusAnswers uses the changed list when it names an issue. In particular, a descendant
// that Dispatch skipped because it was already in the target group needs its exact status read.
func (r *outbox) statusAnswers(ctx context.Context, row record.OutboxRow, write record.StatusWrite, answers map[string]*dispatch.Issue, waitForEvents bool) ([]record.StatusObservation, error) {
	counts := []record.MovedStatus{{Issue: row.Issue, Status: write.Status}}
	if write.Moved != nil {
		counts = append(counts, *write.Moved...)
	}
	shown := make([]record.StatusObservation, 0, len(counts))
	for _, count := range counts {
		observation := record.StatusObservation{MovedStatus: record.MovedStatus{Issue: count.Issue}}
		issue, err := r.statusAnswerRead(ctx, row, count.Issue, answers)
		if err != nil {
			return nil, err
		}
		if issue != nil {
			observation.Status, observation.Seq = issue.Status, issue.LastSeq
		}
		if waitForEvents && observation.Seq > 0 {
			recorded, err := r.recordedIssue(ctx, count.Issue)
			if err != nil {
				return nil, err
			}
			if recorded != nil && recorded.LastDispatchSeq < observation.Seq {
				countedRow := row
				countedRow.Issue = count.Issue
				if err := r.awaitSeen(ctx, countedRow, observation.Seq); err != nil {
					return nil, err
				}
			}
		}
		shown = append(shown, observation)
	}
	return shown, nil
}

func statusEntryIssues(entries []dispatch.StatusChangeEntry) map[string]*dispatch.Issue {
	// Incomplete entries need a read before they can answer the count.
	answers := make(map[string]*dispatch.Issue, len(entries))
	for _, entry := range entries {
		if entry.Issue == nil {
			continue
		}
		if entry.Issue.Status == "" {
			delete(answers, entry.Key)
			continue
		}
		answers[entry.Key] = entry.Issue
	}
	return answers
}

// statusAnswerRead uses a committed step before doing a GET, and shares any GET
// between the status count and gate mark that depend on the same issue.
func (r *outbox) statusAnswerRead(ctx context.Context, row record.OutboxRow, key string, answers map[string]*dispatch.Issue) (*dispatch.Issue, error) {
	if issue, known := answers[key]; known {
		return issue, nil
	}
	issue, err := r.dispatch.IssueRow(ctx, key)
	if err != nil {
		if _, gone := dispatch.PermanentRefusal(err); gone {
			answers[key] = nil
			return nil, nil
		}
		return nil, fmt.Errorf("read Dispatch issue %s to settle status row %d: %w", key, row.ID, err)
	}
	answers[key] = &issue
	return &issue, nil
}

func (r *outbox) detachedGateIssues(ctx context.Context, row record.OutboxRow, answers map[string]*dispatch.Issue) ([]string, error) {
	var keys []string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		keys, err = r.records.ProvisionalGateKeys(ctx, tx, row.ID)
		return err
	}); err != nil {
		return nil, err
	}
	var detached []string
	for _, key := range keys {
		issue, err := r.statusAnswerRead(ctx, row, key, answers)
		if err != nil {
			return nil, err
		}
		if issue != nil && issue.Parent == nil {
			detached = append(detached, key)
		}
	}
	return detached, nil
}

// movedToUndo reads from Dispatch each issue of moved, the issues row's option moves whose
// statuses the record counted (record.StatusWrite.Moved), and answers each that Dispatch shows on
// the other side of the edge of the workflow from its counted status: Dispatch did not move it,
// so its count is to be taken back (settleMoved, applyRefusal). A read Dispatch refuses for
// good (dispatch.PermanentRefusal, an issue it does not know) passes that issue over; any other
// failure of a read is answered as the error, with no issue.
func (r *outbox) movedToUndo(ctx context.Context, row record.OutboxRow, moved []record.MovedStatus) ([]record.MovedStatus, error) {
	if r.dispatch == nil {
		return nil, fmt.Errorf("outbox row %d of %s: no Dispatch client to read the issues its option moved", row.ID, row.Issue)
	}
	var undo []record.MovedStatus
	for _, issue := range moved {
		shown, err := r.dispatch.IssueRow(ctx, issue.Issue)
		if err != nil {
			if _, gone := dispatch.PermanentRefusal(err); gone {
				continue
			}
			return nil, fmt.Errorf("read Dispatch issue %s, which outbox row %d of %s moved, to settle its count: %w", issue.Issue, row.ID, row.Issue, err)
		}
		if record.OutOfWorkflow(shown.Status) != record.OutOfWorkflow(issue.Status) {
			undo = append(undo, issue)
		}
	}
	return undo, nil
}

// runPayload is run of payload, row's decoded effect: its fence check, then its executor.
func (r *outbox) runPayload(ctx context.Context, row record.OutboxRow, payload record.OutboxPayload, statusSettled *bool) error {
	if fencedHere(payload) {
		if ask, isAsk := payload.(record.MergeForwardMessage); isAsk && ask.Step == record.MergeForwardAsk {
			if late, err := r.lateMergeForwardAsk(ctx, row, ask); err != nil || late {
				return err
			}
		} else if late, err := r.outlived(ctx, row, payload); err != nil || late {
			if write, ok := payload.(record.StatusWrite); err == nil && ok && write.TracksCount && write.CountsStatus() {
				return errLateStatusWrite
			}
			return err
		}
	}
	switch value := payload.(type) {
	case record.StatusWrite:
		return r.status(ctx, row, value, statusSettled)
	case record.MessagePost:
		return r.message(ctx, row, value)
	case record.ClaimRelease:
		return r.releaseClaim(ctx, row, value)
	case record.Notice:
		return r.notice(ctx, row, value)
	case record.ControllerNotice:
		return r.controllerNotice(ctx, row, value)
	case record.SuperviseRequest:
		if err := r.supervise(ctx, row, value); err != nil {
			return err
		}
		// Whatever the row made of itself — a task delivered, an earlier generation, a phase left,
		// an issue out of Legion's work — the decisions it named are settled here (settleKept), reading from the
		// claim what became of the task: the run itself is over, and what it did is on the claim.
		return r.settleKept(ctx, row, value, false)
	case record.GateSeed:
		return r.seedGate(ctx, row, value)
	case record.PendingBasisSeed:
		return r.seedPendingBasis(ctx, row, value)
	case record.ReparentSeed:
		return r.seedReparent(ctx, row, value)
	case record.IssueSuspend:
		return r.suspendIssue(ctx, row, value)
	case record.IssueWorkspaceCheck:
		return r.checkIssueWorkspace(ctx, row, value)
	case record.IssueRelease:
		return r.releaseIssue(ctx, row, value)
	case record.RetentionEnd:
		return r.retentionEnd(ctx, row, value)
	case record.RoleMessage:
		return r.roleMessage(ctx, row, value)
	case record.GatedStepsPublish:
		return r.publishGatedSteps(ctx, value)
	case record.ProjectControllerPublish:
		return r.publishProjectController(ctx, row.Issue)
	case record.DesignGatesPublish:
		return r.publishDesignGates(ctx, value)
	case record.RoleHoldersPublish:
		return r.publishRoleHolders(ctx, row, value)
	case record.StepRecord:
		// A step record carrying a rating is the rating a retro gave the plan, which Dispatch
		// takes on the record's rating route alone (publishStepRating). One naming the experiment
		// and the variant of its issue sends them after that write, on the record's experiment
		// route alone (publishStepExperiment), so a Dispatch older than that route takes the
		// record and only the variant waits.
		publish := r.publishStepRecord
		if value.PlanRating != nil {
			publish = r.publishStepRating
		}
		if err := publish(ctx, row, value); err != nil || value.StepExperiment == nil {
			return err
		}
		return r.publishStepExperiment(ctx, row, value)
	case record.PlanRecord:
		return r.publishPlanRecord(ctx, row, value)
	case record.IssueBranch:
		return r.issueBranch(ctx, row, value)
	case record.TaskBranch:
		return r.taskBranch(ctx, row, value)
	case record.CheckWakeDue:
		return r.checkWake(ctx, row, value)
	case record.CheckLook:
		return r.checkLook(ctx, row, value)
	case record.CheckBound:
		return r.checkBound(ctx, row, value)
	case record.RetroBound:
		return r.retroBound(ctx, row, value)
	case record.PhaseEnded:
		return r.phaseEnded(ctx, row, value)
	case record.HookPrompt:
		return r.hookPrompt(ctx, row, value)
	case record.UpdateAsk:
		return r.updateAsk(ctx, row, value)
	case record.MergeQueueRead:
		return r.mergeQueueRead(ctx, row, value)
	case record.MergeQueueRemoval:
		return r.mergeQueueRemoval(ctx, row, value)
	case record.DesignNewsReconcile:
		return r.designChanges(ctx, row)
	case record.ConflictConfirm:
		return r.conflictConfirm(ctx, row, value)
	case record.MergeForwardMessage:
		return r.mergeForwardMessage(ctx, row, value)
	case record.CloseRead:
		return r.closeRead(ctx, row, value)
	case record.CloseWaitPublish:
		return r.closeWaitPublish(ctx, row, value)
	case record.MergeRead:
		return r.mergeRead(ctx, row, value)
	case record.StateChange, record.StateAdmission, record.StateBoot:
		return r.stateEvents(ctx, row, payload)
	default:
		return fmt.Errorf("outbox row %d: no executor for %T", row.ID, payload)
	}
}

// fencedHere says whether run checks payload's fence before its executor runs (outlived): every
// fenced kind (record.FenceOf) but the notice, whose catch-up hands over what it named when it
// does not publish (deliverNotice), the supervise stops (supervise), and the pod's suspension,
// workspace check and release, which check theirs under the store's and the runtime's own fences
// (suspendIssue, checkIssueWorkspace, releaseIssue).
func fencedHere(payload record.OutboxPayload) bool {
	switch payload.(type) {
	case record.Notice, record.SuperviseRequest, record.IssueSuspend, record.IssueWorkspaceCheck, record.IssueRelease:
		return false
	}
	_, carries := record.FenceOf(payload)
	return carries
}

// publishGatedSteps writes the deployment's design-gate steps onto the project's Dispatch row.
// The row's own issue is that project key, and the payload names it too, so the write addresses
// the project the boot that queued it served however the row is read back.
//
// A Dispatch that has not got the route yet answers 404, and nothing here treats that as final:
// the kind is no permanent refusal, so the lane's backoff holds the row until the server has the
// route, which is what lets the daemon and Dispatch deploy in either order.
func (r *outbox) publishGatedSteps(ctx context.Context, payload record.GatedStepsPublish) error {
	if r.dispatch == nil {
		return errors.New("gated steps executor has no Dispatch client")
	}
	if err := r.dispatch.PutGatedSteps(ctx, payload.Project, record.StepNames(payload.Steps)); err != nil {
		return fmt.Errorf("publish the gated steps of %s: %w", payload.Project, err)
	}
	return nil
}

// publishProjectController reads the session and revision on every attempt, including retries of
// a publication queued before a later registration or mint. Dispatch orders the effects by
// revision even if this runner has lost the lease by the time the request arrives.
func (r *outbox) publishProjectController(ctx context.Context, project string) error {
	if r.putProjectController == nil {
		return errors.New("project controller publication requires a broker-enabled Dispatch client")
	}
	if project != r.dispatchProject {
		return fmt.Errorf("project controller publication of %s: %w", project, claim.ErrKeyOfAnotherProject)
	}
	var session string
	var revision int64
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		session, revision, err = store.ControllerPublication(ctx, tx, r.project)
		return err
	}); err != nil {
		return err
	}
	var controller *string
	if session != "" {
		controller = &session
	}
	stored, err := r.putProjectController(ctx, project, controller, revision)
	if err != nil {
		return fmt.Errorf("publish the controller of %s: %w", project, err)
	}
	sameSession := (controller == nil && stored.Session == nil) ||
		(controller != nil && stored.Session != nil && session == *stored.Session)
	if !sameSession || stored.Revision == nil || *stored.Revision != revision {
		var sentSession, returnedSession, returnedRevision any
		if controller != nil {
			sentSession = session
		}
		if stored.Session != nil {
			returnedSession = *stored.Session
		}
		if stored.Revision != nil {
			returnedRevision = *stored.Revision
		}
		r.log.Warn("Dispatch kept a different project controller publication", "project", project,
			"sent_session", sentSession, "returned_session", returnedSession,
			"sent_revision", revision, "returned_revision", returnedRevision)
	}
	return nil
}

// publishDesignGates writes the document each of the issue's design-gate steps records onto the
// issue's Dispatch row. The row's own issue is that issue, and the payload names it too, so the
// write addresses the issue whose gate change queued it however the row is read back. The set is
// sent whole, empty included: it replaces what Dispatch holds, so an issue whose gates record
// nothing clears the set rather than leaving the last one standing. Each entry carries whether it
// holds the issue's tree as the payload says it (record.DesignGateDocument.Holds), null for a row
// an older daemon queued.
//
// A Dispatch that has not got the route yet answers its router's 404 under the code NOT_FOUND,
// and nothing here treats that as final (permanentRefusal, which ends the row on ISSUE_NOT_FOUND
// alone): the lane's backoff holds the row until the server has the route, which is what lets the
// daemon and Dispatch deploy in either order.
func (r *outbox) publishDesignGates(ctx context.Context, payload record.DesignGatesPublish) error {
	if r.dispatch == nil {
		return errors.New("design gates executor has no Dispatch client")
	}
	gates := make([]dispatch.DesignGateDocument, len(payload.Gates))
	for i, gate := range payload.Gates {
		gates[i] = dispatch.DesignGateDocument{Step: string(gate.Step), ArtifactID: gate.ArtifactID, Holds: gate.Holds}
	}
	if err := r.dispatch.PutDesignGates(ctx, payload.Issue, gates); err != nil {
		return fmt.Errorf("publish the design gates of %s: %w", payload.Issue, err)
	}
	return nil
}

// publishRoleHolders writes the session of each Legion role of the issue whose claim holds it
// (supervise.HoldsRole, record.Postgres.RoleHolders) onto the issue's Dispatch row: a claim the
// idle release suspended keeps its role, so neither the release of an idle pod nor the wake that
// brings it back changes the set. The set is read from the claims now, in a transaction of its
// own, not when the row was queued: a claim that ended after the queue is gone from it, and two
// claim changes of one issue never publish a stale set. It is sent whole, empty included, since it
// replaces what Dispatch holds, so a role whose claim ended leaves the set with no delete route.
//
// A Dispatch that has not got the route yet answers its router's 404, which execute makes a wait,
// so the daemon and Dispatch deploy in either order. Every other answer is decided by
// permanentRefusal: the route's own 404 ISSUE_NOT_FOUND and a coded 400 end the row, and a 5xx, a
// codeless 4xx, a 401, a 403, a handler's 404 NOT_FOUND "not found" and a transport failure are
// failures retried on the row's backoff. Of those, two 403s refuse the daemon's token
// (putIssueRoleHolders in packages/envoy/internal/dispatch/api/issue_role_holders.go). A Dispatch
// whose DISPATCH_LEGION_STATUS_SCOPE is on answers ROLE_HOLDER_FORBIDDEN to every token but one
// that proves the session legion-daemon:<PROJECT> of the issue's project and holds the
// legion-status scope (roleHolderForbiddenCode). On a project whose proven_sessions is on, Dispatch
// answers ROLE_HOLDER_NOT_PROVEN to a token that does not prove that session
// (roleHolderNotProvenCode). Each is read as a status write's LEGION_STATUS_SCOPE_REQUIRED is
// (decision 12 of dispatch://INFRA-4730; dispatch://INFRA-4730/comment/14e96b87-f9a1-4b67-8fda-7d0c6605be9b
// for ROLE_HOLDER_NOT_PROVEN): the row is kept and written again, each refusal logs a line naming
// the code and the issue, and the first refusal of any of the three codes in this daemon's run
// queues the controller's one status-scope notice (tellStatusScopeOnce). That notice tells a person
// how to give the daemon such a token (statusScopeRemedy).
func (r *outbox) publishRoleHolders(ctx context.Context, row record.OutboxRow, payload record.RoleHoldersPublish) error {
	if r.dispatch == nil {
		return errors.New("role holders executor has no Dispatch client")
	}
	var held []record.RoleHolder
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.RoleHolders(ctx, tx, payload.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("read the role holders of %s: %w", payload.Issue, err)
	}
	holders := make([]dispatch.RoleHolder, len(held))
	for i, holder := range held {
		holders[i] = dispatch.RoleHolder{Role: string(holder.Role), Session: holder.Session}
	}
	err := r.dispatch.PutRoleHolders(ctx, payload.Issue, holders)
	if err == nil {
		return nil
	}
	published := fmt.Errorf("publish the role holders of %s: %w", payload.Issue, err)
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden ||
		(refusal.Code != roleHolderForbiddenCode && refusal.Code != roleHolderNotProvenCode) {
		return published
	}
	r.log.Warn(roleHolderRefusedLine,
		"row", row.ID, "issue", payload.Issue, "code", refusal.Code)
	if tellErr := r.tellStatusScopeOnce(ctx, row, fmt.Sprintf(
		"Dispatch refused the daemon's publication of the role holders of %s with %d %s. Dispatch takes a publication from a token that proves the session %s and holds the legion-status scope, and the token the daemon writes Dispatch with is not such a token. The daemon keeps the publication and writes it again. Dispatch lets the issue's architect write the status of the issues below it only once the daemon's own token has published that architect. %s",
		payload.Issue, refusal.Status, refusal.Code, dispatch.DaemonSession(payload.Issue), statusScopeRemedy(payload.Issue))); tellErr != nil {
		return errors.Join(published, tellErr)
	}
	return published
}

// publishStepRecord writes one start or one end of a step onto Dispatch's record of it, under the
// row's issue and the record's own id. Dispatch writes each field once and keeps what the write
// leaves out, so the start, the end, the rating and the variant land in any order, and a write
// that runs again after a lost answer, or after its variant waited, changes nothing.
//
// A Dispatch that has not got the route yet answers its router's 404, which execute makes a wait,
// so the daemon and Dispatch deploy in either order, and once Dispatch serves the route the row's
// next run writes the record and ends it. Every other answer is decided by recordRefused: a refusal
// its route makes for good ends the row, and anything else is a failure retried on the row's
// backoff.
func (r *outbox) publishStepRecord(ctx context.Context, row record.OutboxRow, payload record.StepRecord) error {
	if r.dispatch == nil {
		return errors.New("step record executor has no Dispatch client")
	}
	if err := r.dispatch.PutStep(ctx, row.Issue, payload.ID, stepWriteOf(payload)); err != nil {
		return fmt.Errorf("write the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

// publishStepRating writes the rating a retro gave the plan, which payload carries, onto the
// retro's record on Dispatch, under the row's issue and the record's own id, through the record's
// rating route (dispatch.Client.PutStepRating), with the record's identity, so the write makes the
// record where the retro's start and end have not landed yet. Its answers are decided as a step
// record's are (publishStepRecord).
func (r *outbox) publishStepRating(ctx context.Context, row record.OutboxRow, payload record.StepRecord) error {
	if r.dispatch == nil {
		return errors.New("step record executor has no Dispatch client")
	}
	if err := r.dispatch.PutStepRating(ctx, row.Issue, payload.ID, stepWriteOf(payload), dispatch.PlanRating(*payload.PlanRating)); err != nil {
		return fmt.Errorf("write the rating of the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

// publishStepExperiment writes the experiment and the variant of the record's issue, which payload
// carries, onto its record on Dispatch, under the row's issue and the record's own id, through the
// record's experiment route (dispatch.Client.PutStepExperiment), with the run's identity. run sends
// it only once the record's own write was taken, so a Dispatch older than that route still holds
// the record: its router's 404 makes the row wait (execute), and each run of the waiting row sends
// the record's own write again before the pair, which changes nothing Dispatch holds. Its answers
// are decided as a step record's are (publishStepRecord).
func (r *outbox) publishStepExperiment(ctx context.Context, row record.OutboxRow, payload record.StepRecord) error {
	if r.dispatch == nil {
		return errors.New("step record executor has no Dispatch client")
	}
	if err := r.dispatch.PutStepExperiment(ctx, row.Issue, payload.ID, stepWriteOf(payload), dispatch.StepExperiment(*payload.StepExperiment)); err != nil {
		return fmt.Errorf("write the variant of the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

// stepWriteOf is the step write of payload's fields, the rating and the experiment aside: the
// identity of the run, and each field of its start or its end that payload carries. Answers stay
// nil where payload's are, and an empty list stays an empty list, which Dispatch keeps as a step
// with no call.
func stepWriteOf(payload record.StepRecord) dispatch.StepWrite {
	var answers *[]dispatch.ModelCalls
	if payload.Answers != nil {
		converted := make([]dispatch.ModelCalls, len(*payload.Answers))
		for i, answer := range *payload.Answers {
			converted[i] = dispatch.ModelCalls(answer)
		}
		answers = &converted
	}
	return dispatch.StepWrite{Task: payload.Task, Step: payload.Step, Kind: payload.Kind, Role: payload.Role,
		Type: payload.Type, Agent: payload.Agent, Generation: payload.Generation, Session: payload.Session,
		Model: payload.Model, SetModel: payload.SetModel, Answers: answers, StartedAt: payload.StartedAt,
		EndedAt: payload.EndedAt, Result: payload.Result, ReturnedTo: payload.ReturnedTo, Report: payload.Report}
}

// publishPlanRecord writes the plan one run of an issue carries out onto Dispatch, under the row's
// issue and the plan's own id, one for each run. The source, the document, the version and the
// tasks are one fact, which each write carries whole: Dispatch replaces all four for a version
// above the one it holds and changes nothing for one at or below it, a version left out (the
// source default) counting as 0, so a write that runs again after a lost answer, or arrives after a
// later version's, changes nothing. A Dispatch that has not got the route yet answers its router's
// 404, which execute makes a wait; every other answer is decided by recordRefused, as a step
// record's is.
func (r *outbox) publishPlanRecord(ctx context.Context, row record.OutboxRow, payload record.PlanRecord) error {
	if r.dispatch == nil {
		return errors.New("plan record executor has no Dispatch client")
	}
	tasks := make([]dispatch.PlanTask, len(payload.Tasks))
	for i, task := range payload.Tasks {
		tasks[i] = dispatch.PlanTask(task)
	}
	plan := dispatch.PlanWrite{Generation: payload.Generation, Source: payload.Source,
		PlanDocument: (*dispatch.PlanDocument)(payload.PlanDocument), Tasks: tasks}
	if err := r.dispatch.PutPlan(ctx, row.Issue, payload.ID, plan); err != nil {
		return fmt.Errorf("write the plan record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

// recordRefused is whether Dispatch refused a step record, a rating, a variant or a plan in a way
// no retry changes: an issue it does not have (404 ISSUE_NOT_FOUND), a body it will never take (a
// coded 400 the shared rule calls final, which leaves out the refusal of a field this daemon added
// by a Dispatch from before #2461; a refusal naming the rating is no such refusal, since no
// Dispatch refused the rating by name), a writer its route refuses (403 STEP_WRITER, which the
// step, the rating, the experiment and the plan routes all answer: the daemon names its own
// session on every write, so the route's rule and the daemon's disagree) and an id of another
// issue (409 STEP_OTHER_ISSUE, or PLAN_OTHER_ISSUE for a plan).
// Everything else retries: a handler's 404 NOT_FOUND, which the code, not the status, tells from
// ISSUE_NOT_FOUND, an outage, "come back later", a codeless answer and a credential an operator
// restores. The router's NOT_FOUND of a Dispatch older than the route never reaches it: execute
// makes that answer a wait.
func recordRefused(err error) bool {
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) {
		return false
	}
	switch refusal.Status {
	case http.StatusNotFound:
		return refusal.Code == dispatch.IssueNotFound
	case http.StatusBadRequest:
		_, permanent := dispatch.PermanentRefusal(err)
		return permanent
	case http.StatusForbidden:
		return refusal.Code == steprecord.CodeWriter
	case http.StatusConflict:
		return refusal.Code == steprecord.CodeOtherIssue || refusal.Code == steprecord.CodePlanOtherIssue
	}
	return false
}

// message posts a message row once: a retried row that finds its own marker on the issue posts
// nothing more. A row whose message links an artifact puts that document on the issue first
// (messageArtifact), so the link never names a document that is not there yet.
func (r *outbox) message(ctx context.Context, row record.OutboxRow, payload record.MessagePost) error {
	if r.dispatch == nil {
		return errors.New("dispatch message executor has no Dispatch client")
	}
	marker := record.MessageMarker(row.ID)
	bodies, err := r.dispatch.MessageBodiesSince(ctx, row.Issue, row.CreatedAt.Add(-messageReadSkew))
	if err != nil {
		return fmt.Errorf("read Dispatch messages for %s: %w", row.Issue, err)
	}
	for _, body := range bodies {
		if strings.Contains(body, marker) {
			return nil
		}
	}
	if payload.Artifact != nil {
		refusal, err := r.messageArtifact(ctx, row, *payload.Artifact)
		if err != nil {
			return err
		}
		if refusal != nil {
			payload.Body += fmt.Sprintf("\n\nDispatch refused the full list that this message links, with status %d and code %s.", refusal.Status, refusal.Code)
		}
	}
	if err := r.dispatch.PostMessage(ctx, row.Issue, payload.Posted(row.ID)); err != nil {
		return fmt.Errorf("post Dispatch message for %s: %w", row.Issue, err)
	}
	return nil
}

// messageArtifact puts on the issue the document a message links. It reads the issue's artifacts
// and uploads only when none has the document's name, so a row that runs again after its upload
// writes no second version. A read or an upload Dispatch refuses the same way on every run
// (dispatch.PermanentRefusal) is logged and answered, and the message is posted all the same with
// a sentence that says so: the message is the issue's one word on what it carries, and a document
// it could not hold must not cost it that (dispatch://INFRA-2704). Any other failure fails the
// run, and the row runs again. So does an upload Dispatch filed under a slug other than the
// name, since the link names the document by that name.
func (r *outbox) messageArtifact(ctx context.Context, row record.OutboxRow, artifact record.MessageArtifact) (*dispatch.Error, error) {
	held, err := r.dispatch.Artifacts(ctx, row.Issue)
	if err == nil && slices.ContainsFunc(held, func(document dispatch.Artifact) bool { return document.Slug == artifact.Name }) {
		return nil, nil
	}
	slug := ""
	if err == nil {
		slug, err = r.dispatch.UploadArtifact(ctx, row.Issue, artifact.Name, artifact.Content)
	}
	if refusal, permanent := dispatch.PermanentRefusal(err); permanent {
		r.log.Error("outbox Dispatch message's document refused by Dispatch; the message is posted and says so",
			"row", row.ID, "issue", row.Issue, "artifact", artifact.Name, "status", refusal.Status, "code", refusal.Code, "error", err)
		return refusal, nil
	}
	if err != nil {
		return nil, fmt.Errorf("put the document %s of a Dispatch message on %s: %w", artifact.Name, row.Issue, err)
	}
	if slug != artifact.Name {
		return nil, fmt.Errorf("put the document %s of a Dispatch message on %s: Dispatch filed it under %s, so the message's link would name no document", artifact.Name, row.Issue, slug)
	}
	return nil, nil
}

// notice publishes a notice row to its architect (noticeArchitect), on that architect's own role
// topic, and to nothing else: a catch-up to the architect of its own issue, whose state it states,
// a reparented notice to the architect it names, and every other notice to the architect that
// owns its issue on the Dispatch chain (R18 of dispatch://INFRA-3320). Every notice kind is for an
// architect, and no claim subscribes to an issue topic (packages/pi-legion/src/claim-session.ts),
// so no issue topic carries one. The architect and the earlier notices it waits behind are read
// from one snapshot of the chains (notice_routing.go). A notice waits behind an earlier notice of
// the project that is held for the same architect, so each architect is told in the order the
// notices were written: on its backoff (errNoticeWaits), or, when the earlier row is itself due at
// a moment still ahead, at that moment and once (wait.Until). A notice whose owner walk meets a
// chain the copy cannot show to its top waits too, until the chain is known. A role topic with no
// live holder refuses the publish (notify.ErrNoHolder): while the architect's claim can hold its
// role again — relaunching, suspended by the operator, by the controller or by a stop of its issue
// (the operator's or the controller's suspension until that holder's resume, or the operator's,
// lifts it), or released for being idle — the row is held for it; once nobody will hold that role
// for this notice — the claim has failed or retired, or this daemon does not supervise it — the
// row finishes undelivered with one log line. So does a row whose architect cannot be resolved
// from the record, or a child's close or status change with no architect above its issue
// (errNoticeUnroutable), which holds back no later notice either, and, before any
// publish, a changes request the person's approval followed while it waited (changesSuperseded),
// and a catch-up while its issue is out of the workflow by its status or its phase
// (record.InLegionsWork), whose next launch writes a fresh one. A person's spec decision in a notice
// that finishes undelivered because nobody will hold the role goes to the controller instead
// (parkDecision), and so does a notice of the issue pod's disk (tellControllerOfKeptPod).
// What the listener's answer to the publish then decides — a delivery the architect's session did
// not confirm, a holder that cannot take the payload, a forward the listener's own NATS grant
// denies, a holder only unresponsive, a role nobody holds — is the re-hold policy's
// (noticeAnswered, notice_exceptions.go), which a role-lane exception of an earlier listener
// reaches by the same route (rehold). A listener of this release never answers that a session
// did not confirm a delivery (`receipt_timeout`): no session confirms a forward any more, and
// every forward its stream did not store is `delivery_failed` (dispatch://INFRA-771), so that
// answer reaches the policy only from a listener of the deployed, older build, until that
// rollout finishes.
// The runner executes a row it leased from memory, so a row deleted under its lease since (a
// catch-up a newer ready dropped, or a changes request a clear of its generation dropped,
// errNoticeRowGone) is found gone in the tree's snapshot and finishes without a publish, and so
// does a catch-up a newer one superseded (catchUpSuperseded, read against the
// row's own issue as the snapshot holds it and its architect's claim as it runs now): the re-hold
// reads the claim from memory and writes its copy outside ApplyFact's lock, so it can lose the
// race to a ready and commit an older copy after the fresh catch-up. A catch-up that publishes
// records the telling and forgets the decisions it named (toldKept, settleTold), but for a kept
// approval that the told standing alone withheld from a text published under its key before that
// telling, which the delivery marks before each such publish (withheldKept), and whose row it
// leaves kept; one a newer catch-up superseded hands them to a fresh catch-up instead
// (supersededKept), since the newer one was composed without them; one that finishes any other
// way leaves them claimed until its row's deletion releases them, for the architect's next ready
// to name. However the row ends, a catch-up that told its decisions in any run forgets them here
// rather than let its ending release what the architect has already heard.
//
// A row the wake pacing held to its turn (record.Notice.PacedAt) writes the line a wake writes,
// once, on the attempt that publishes it (noticeAnswered's wakeRan, notice_exceptions.go):
// running the row is the wake only if the architect is given the catch-up to read.
//
// A notice that is no catch-up is of the run and phase entry its issue stood at when it was
// queued (record.Notice's fence), and its delivery reads the run alone (record.LateAt, the
// architect's ruling of 2026-11-21 on dispatch://INFRA-3320): one of an earlier phase entry of the
// run the issue stands in is still news for its architect and is delivered, while one of an
// earlier run tells no architect anything of the issue as it stands now and finishes here,
// unpublished and unrouted (outlived). Its delivery starts and resumes no claim: it waits for an
// architect claim a stop suspended, and wakes only one an idle release suspended (deliverNotice).
// A catch-up is judged by its own supersession instead (deliverNotice), against its run and its
// architect's launch, since it names what the issue is owed whatever entry it stands at and what
// it claims is handed over only by that rule.
//
// An owner-step row ends its notice when its row finishes, told or not, in the finish's own
// transaction (finish, finishOwnerStep), so no end of the row here can leave the end of its notice
// out. A told one has its mark written at the publish (ownerStepTold), before that end.
func (r *outbox) notice(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	if payload.CatchUp == nil {
		if late, err := r.outlived(ctx, row, payload); err != nil || late {
			return err
		}
	}
	if err := r.deliverNotice(ctx, row, payload); err != nil {
		return err
	}
	return r.settleTold(ctx, row, payload)
}

// wakeRan is the one line a wake the outbox runs writes, where it runs: the catch-up a start row
// wrote in place of a launch, which the pacing held until the moment it reserved (workflow's
// claimReady). It is the shape internal/supervise composes for every wake of the daemon,
// prepended with the claim this one wakes (supervise.WakeRanMessage, WakeRanFields): the shape is
// what matters to its reader, since one grep over the daemon's log finds every wake of a restart
// or a plugin wave, whichever lane caused it, and counts the wakes of a minute against the rate
// and burst each line names. The claim is the architect the catch-up goes to, the architect of
// the row's own issue (noticeArchitect; QueueCatchUp writes the row on that issue), spelled as a
// machine's own lines spell a claim, since this logger is the runner's and carries no claim of its
// own — where a machine's logger carries one already, which is why the field is this caller's to
// add.
//
// The line is written on the attempt that publishes, and so once for the row: a row that waits
// behind an earlier notice of the same architect (errNoticeWaits, wait.Until), finds its role
// topic unheld, or meets a transient publish failure runs again on its backoff, and a line per
// attempt would count one wake many times in the minute it lands in (scripts/wake-windows.py
// counts every paced line and builds a window for each).
//
// How long the wake waited is the row's own record, not a clock and not its next_at: the notice
// carries both the moment the pacing let it out and the moment its hold began, so PacedAt less
// PacedFrom is what the pacing held this wake for, whatever a retry since has written into
// next_at (record.Notice.PacedAt, PacedFrom, the store's RetryOutbox). The pair is one clock's:
// the row's created_at is the database's now() at the start of the fact's transaction, so a wake
// read against it would be the engine's clock less the database's. A row the pacer let straight
// out — the first wake of a wave, let out at the instant it joined, after the commit of the fact
// that wrote it — has PacedAt written as PacedFrom (record.ReleaseHeldCatchUp), so it does not
// report that transaction's or its commit's duration as a wait. It waited nothing and says so,
// as supervise's line does; reading the wait from the runner's clock instead would call every
// such row held, by however long the lane took to pick it up.
//
// The pace the line names is the one the daemon holds its machines to (supervise.WakePace, set in
// openSupervision), the rate and the burst alone. The queue is the pacer's second, which every
// catch-up waits in (catchUpPacing, dispatch://INFRA-5682 R2), and the turns are the ones its
// let-out recorded on the notice (record.Notice.PacedTurns), which a re-held copy keeps. A
// catch-up carries no message, so the line never says it came late for one. A test that builds
// the runner by hand over a supervisor with no pace reads the pacing off, which is that line's
// own reading of it.
func (r *outbox) wakeRan(row record.OutboxRow, notice record.Notice) {
	architect, _ := claim.NewToken(r.project, row.Issue, claim.RoleArchitect)
	pace := r.supervisor.deps.WakePace
	fields := append([]any{"claim", string(architect)},
		supervise.WakeRanFields(supervise.WakeCatchUp, true, notice.PacedAt.Sub(notice.PacedFrom),
			wakepace.Let{At: notice.PacedAt, Queue: wakepace.Second, Turns: notice.PacedTurns}, false, pace.Rate, pace.Burst)...)
	r.log.Info(supervise.WakeRanMessage, fields...)
}

// deliverNotice is the notice executor's own work: routing the notice, publishing it, and settling
// what a catch-up that will never publish named. Its endings are notice's to read.
//
// A changes request the person's approval followed finishes first, with nothing published and
// one line that names the approved version (stillOwed's changesSuperseded): the workflow
// asked when it queued the notice (workflow's tellChanges), but a row waits here while its
// architect's pod is released or relaunching, and a copy a listener's report queued again
// (reholdNotice) comes through here too, so the delivery asks again on every attempt. It comes
// before the routing because nothing after it can make the request the person's word again: a
// released pod is not woken for it (wakeForDelivery), a later notice of the same architect, the
// approval's own design-approved notice among them, is not held behind it (earlierNoticeFor),
// and a tree whose architect stopped with it would not relay it to the controller either
// (parkDecision also asks workflow.NoticeSuperseded). One window is left: an approval that commits
// between that read and the publish, which reaches the architect after the request it answered.
//
// A catch-up is published as the issues its architect owns stand at this delivery, not as they
// stood when the row was queued: the delivery's one read of the chains composes it again for the
// row's own issue (readNoticeTree, workflow.TreeCatchUp: the issue and every issue under it on the
// Dispatch chain), and its record half (record.CatchUpTree) is replaced whole with what
// that read states, as the notice's Reason is, so a gate registered or an issue added while the
// row waited reaches the architect with the catch-up (dispatch://INFRA-2819). The Reason keeps in
// front of it the sentence of what the architect's last process ended that the row was queued
// with (record.CatchUp.Relaunch), which stays the row's. Decided is written again in that read
// from the decisions the row claimed, each asked of the gates as they stand then
// (workflow.SupersedingApproval), so a decision that stopped being the person's word while the row
// waited is not named. The order is the fence's: whether a newer catch-up supersedes this one
// (catchUpSuperseded) is read on the payload as the row holds it, before anything is replaced,
// because the fence compares the row's Generation and Launch with the row's issue and its
// architect's claim as they are now, and a payload composed from the issue now would compare the
// issue with itself and never be superseded. So Generation and Launch stay the row's. So does
// Kept: the row's own queueing claimed those decisions for this row (workflow.EnqueueNaming), and
// the settling that follows the publish (settleTold, supersededKept) is keyed to what the row
// claimed, not to what a read at delivery would name. The one thing the settling takes from the
// read is whether Decided leaves out the kept approval because the told standing alone withholds
// it (recomposedCatchUp.withheld). That is marked under the key before the publish, on every
// attempt whose text withholds it until the key is told (withheldKept, which says why the mark
// does not wait for the answer).
func (r *outbox) deliverNotice(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	if r.notices == nil {
		return errors.New("notice executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return errors.New("notice executor has no claim supervisor")
	}
	issue, snapshot, recomposed, err := r.readNoticeTree(ctx, row, payload)
	if errors.Is(err, errNoticeRowGone) {
		r.log.Info("outbox notice finished without publishing: its row was deleted under its lease", "row", row.ID, "kind", payload.Kind, "issue", row.Issue)
		return nil
	}
	var superseded changesSuperseded
	if errors.As(err, &superseded) {
		r.log.Info("outbox changes request finished without publishing: the person's approval followed it", "row", row.ID, "issue", row.Issue,
			"version", payload.Version, "approved", superseded.approved)
		return nil
	}
	if errors.Is(err, errNoticeUnroutable) {
		r.log.Error("outbox notice finished undelivered: it has no architect", "row", row.ID, "kind", payload.Kind, "issue", row.Issue, "error", err)
		return nil
	}
	if err != nil {
		return err
	}
	// A catch-up goes to the architect of its own issue and to no other (noticeArchitect), so it is
	// judged against that architect's claim and that issue's generation: a child's catch-up is
	// superseded by the child's architect's later launch, never by the one above it. A notice whose
	// owner walk meets a chain the copy cannot show to its top waits (errNoticeWaits), and a child's
	// close or status change whose walk ends at its own issue finishes undelivered
	// (errNoticeUnroutable).
	architect, err := noticeArchitect(snapshot.noticeRoute, issue, payload, r.holdsItsRole)
	if errors.Is(err, errNoticeUnroutable) {
		r.log.Info("outbox notice finished undelivered: no architect stands above its issue", "row", row.ID, "kind", payload.Kind, "issue", row.Issue, "error", err)
		return nil
	}
	if err != nil {
		if errors.Is(err, record.ErrChainUnknown) && r.noteUnknownChain != nil {
			// The wait ends only once R16's re-read makes the chain known, and the re-read reads
			// Dispatch again only for the keys noted to it. An admission pass notes each live
			// record it reads on such a chain (record.Store.LiveIssues), but only when a fact runs
			// the pass, and an issue at phase done is in no pass at all: one whose merge's close
			// took it out of Legion's work, say, whose child-closed the workflow queued on that
			// chain (workflow's leave). So each attempt notes the row's issue, as a waiting
			// re-parent seed notes its parent (seedReparent); the re-read holds a noted key once,
			// on its own backoff, so a note at each attempt adds no Dispatch read.
			r.noteUnknownChain(row.Issue)
		}
		return fmt.Errorf("the architect of %s: %w", row.Issue, err)
	}
	var withheld bool
	if payload.CatchUp != nil {
		held := r.supervisedClaim(architect).Claim
		if catchUpSuperseded(*payload.CatchUp, held, &issue) {
			// A row that published before told what it named and settles after this run
			// (settleTold); one that never published hands the decisions it names to a fresh
			// catch-up, since the newer catch-up was composed from what nobody claimed and left
			// them out. A catch-up that names none hands nothing over.
			if payload.CatchUp.Kept != nil {
				_, told := payload.Published(row.ID)
				if err := r.supersededKept(ctx, row.Issue, row.ID, told); err != nil {
					return err
				}
			}
			r.log.Info("outbox catch-up finished without publishing: a newer catch-up supersedes it", "row", row.ID, "issue", row.Issue,
				"generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return nil
		}
		// An issue out of Legion's work (record.InLegionsWork: by its status, or done, as a parked
		// issue stays when a person writes a running status on it without a todo) has its architect
		// suspended or retired with its launch and its generation kept, so nothing supersedes the
		// row. It finishes here, before any publish, since no ready queues a catch-up while the
		// issue is out of the workflow (workflow's claimReady, the same rule) and its next launch
		// writes a fresh one. A root is no exception: a stop leaves every issue's claims suspended
		// alike (R20 of dispatch://INFRA-3320).
		if !record.InLegionsWork(issue) {
			r.log.Info("outbox catch-up finished undelivered: its issue is out of the workflow", "row", row.ID, "issue", row.Issue,
				"status", issue.Status, "phase", issue.Phase, "generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return nil
		}
		delivered := *payload.CatchUp
		delivered.CatchUpTree, delivered.Decided = recomposed.tree, recomposed.decided
		payload.CatchUp, payload.Reason = &delivered, recomposed.reason
		withheld = recomposed.withheld
	}
	// The architect whose stop_task stopped the task is answered by its own call, so a
	// task-stopped notice that names it finishes here, and the one the issue's notices reach is
	// told only when that is another claim (record.Notice.StoppedBy). Published keeps the field,
	// so a re-held copy is judged the same way.
	if payload.StoppedBy == architect {
		r.log.Info("outbox notice finished without publishing: its architect stopped the task itself",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect)
		return nil
	}
	// An owner-step names the run of the acceptance it tells (record.Notice.OwnerStep), and a run
	// that ended, or an issue that a hold or a move took off its acceptance, makes it stale: it
	// finishes undelivered with one line, before it wakes anyone (ownerStepRuns). The Reason of one
	// that runs is the whole task of the owner's acceptance as the workflow composed it (workflow's
	// tellOwner), and a later version of the plan can change the text of its task's block while the
	// row waits, so the Reason takes the text the plan in force gives now for the run's own task
	// (record.NoticeStep.Task) in its owners part (withTextInForce) before Published, and the
	// publish and the copy noticeAnswered holds again carry one text. A notice records no
	// generation (record.Notice), so the read is held to the issue's generation as readNoticeTree
	// read it at the start of this delivery, before ownerStepRuns' own read; a new generation ends
	// the run, so a notice of an earlier generation is stopped by that run check. A failed read
	// retries the row rather than publish the text the Reason was composed with.
	if payload.OwnerStep != nil {
		runs, err := r.ownerStepRuns(ctx, row.Issue, *payload.OwnerStep)
		if err != nil {
			return err
		}
		if !runs {
			r.log.Info(ownerStepStaleLine, "row", row.ID, "issue", row.Issue, "architect", architect, "phase", payload.Phase,
				"task", payload.OwnerStep.Task, "place", payload.OwnerStep.Place, "starts", payload.OwnerStep.Starts)
			return nil
		}
		if payload.Reason, err = withTextInForce(ctx, r.pool, r.records, row.Issue, issue.Generation, payload.OwnerStep.Task, payload.Reason); err != nil {
			return fmt.Errorf("read the text of the task of %s's owner-step: %w", row.Issue, err)
		}
	}
	notice, key := payload.Published(row.ID)
	// A notice whose owning architect's pod was released is that architect's still (holdsRole),
	// and this is the wake that brings it back for it: the row waits on its backoff, as it waits
	// for an architect that is relaunching, and publishes once the woken session holds its role.
	// A launch of the architect the wake pacing holds is waited for until it runs, the claim read
	// again at its turn or parkedWakeBound on, whichever comes first (parkedWait), and the wait is
	// a notice held for its architect still (errNoticeWaits).
	if waits, turn, err := r.wakeForDelivery(ctx, architect, "a notice of "+row.Issue, row.HeldByPause); err != nil {
		return err
	} else if !turn.IsZero() {
		return fmt.Errorf("%w: %w", errNoticeWaits, r.parkedWait(turn, fmt.Sprintf("notice row %d waits for %s's launch, which the wake pacing holds until %s",
			row.ID, architect, turn.UTC().Format(time.RFC3339))))
	} else if waits {
		return fmt.Errorf("%w: %s's pod was released and is coming back for notice row %d", errNoticeWaits, architect, row.ID)
	}
	if earlier, due, held := earlierNoticeFor(snapshot, architect, r.holdsItsRole); earlier != 0 {
		// A catch-up the wake pacing still holds in its queue has no moment of its own
		// (earlierNoticeFor's held, record.CatchUpIsHeld), so this row waits for the pacer's
		// estimate of its place (catchUpPacing.estimate), or parkedWakeBound where that comes
		// first (parkedWait): a change to the queues or to the pace can move the estimate earlier
		// or later, and a held row with no place yet has none, so the row reads again within the
		// bound.
		if held {
			estimate := r.catchUps.estimate(earlier)
			if !estimate.After(r.now()) {
				estimate = r.now().Add(parkedWakeBound)
			}
			return r.parkedWait(estimate, fmt.Sprintf("%s's notice row %d waits behind its catch-up, row %d, which the wake pacing holds",
				architect, row.ID, earlier))
		}
		// The row the fence holds this one behind is due at a known moment when the wake pacing
		// holds it: the moment the pacing reserved for a catch-up (record.Notice.PacedAt), or its
		// next read of the architect's parked launch, at most parkedWakeBound out (parkedWait).
		// This row runs once, then, rather than climbing its backoff to it — over a hold of tens
		// of minutes that is a Warn every attempt from the seventh (settle), about one wake's
		// worth of noise per architect in a wave. The hold itself is right: it keeps the
		// architect to the one wake its catch-up is.
		if now := r.now().UTC(); due.After(now) {
			return wait.Until(due, fmt.Sprintf("%s's notice row %d waits behind its row %d, due at %s",
				architect, row.ID, earlier, due.Format(time.RFC3339)))
		}
		return fmt.Errorf("%w: %s's notice row %d waits behind its row %d", errNoticeWaits, architect, row.ID, earlier)
	}
	if withheld {
		if err := r.withheldKept(ctx, row.Issue, key); err != nil {
			return err
		}
	}
	// The owner's claim is read before the publish of an owner-step, and the publish answers the
	// session the listener forwarded it to; which of the two the step's run records is
	// ownerStepTold's.
	var told supervise.Claim
	if payload.OwnerStep != nil {
		told = r.supervisedClaim(architect).Claim
	}
	recipient, published := r.publishTo(ctx, notify.RoleTopicPrefix+string(architect), noticeSummary(payload.Kind, row.Issue), notice, key)
	if published == nil && payload.OwnerStep != nil {
		if err := r.ownerStepTold(ctx, row.Issue, *payload.OwnerStep, told, recipient); err != nil {
			return err
		}
	}
	return r.noticeAnswered(ctx, row, payload, snapshot, architect, published)
}

// roleMessage publishes one message to a role's topic, keyed by the row so a retried row is one
// delivery (record.RoleMessage). A role with no live holder is told nothing and the row is done:
// the message reports a moment - a head's checks as they settled - that has passed by the time
// anyone claims the role, and every recipient reads the pull request on GitHub for itself, so
// waiting would retry forever for a message that is stale when it lands. A holder that refuses
// the message's delivery mode (notify.ErrRefusedByHolder), and the listener's own NATS grant
// denying the forward (notify.ErrPublishDenied), end the row the same way, since both refuse
// every attempt until a session or an operator changes them; a holder that did not confirm in
// time (notify.ErrNotDelivered) is retried on the row's backoff as any failed publish is. So is a
// holder the listener calls only unresponsive (notify.ErrHolderUnresponsive): its session is past
// the listener's live window but still holds the role, so the message is kept for it rather than
// dropped as a message to a role nobody holds (dispatch://INFRA-392).
//
// A role whose claim is released ends the row before the publish, with no wake (record.RoleMessage
// says why). The claim is read from its machine's View, as wakeForDelivery reads it. One window is
// left: a release between this read and the publish, which the listener refuses (holder_lapsed)
// and wakes the role on. An outbox with no supervisor (a test's), or a role no machine of this
// daemon holds, publishes as before.
//
// A row a project's pause held (record.OutboxRow.HeldByPause) is ended neither for its released
// claim nor for its role having no live holder while it is owed to its role (R4 of
// dispatch://INFRA-3759): a pause, not a release, took the session the message was for
// (store.StoppedByAPause), and without the pause the role would have had it. The row waits for the
// role to come back, and is published to the role's session once it is back. Its publish is what
// brings the role back: the listener answers that the role has no live holder
// (notify.ErrNoHolder), which for this row is a routine wait (routineWaiting), and reports the
// role's wake beside that answer, and the workflow's wake of a role the pause stopped is that
// pause's held wake, whose task says the pause stopped the session (workflow.WakeTask). The row
// takes no wake of its own, since a delivery wake resumes the role with no task. While the wake
// pacing holds the role's launch over no process, the row waits for that launch's turn
// (parkedLaunch, parkedWait), as a hook prompt does.
//
// The debt reads no ready: the woken agent says it is ready (supervise.SaidReady) before its
// plugin claims the role's topic, and the listener answers a publish in that gap as it answers the
// stopped session, so a live role is owed the row too. Nor does it ask which pause held the row: a
// second pause that begins before the role is back stops nothing of the released role but holds
// the row again, and its resume marks the row with that second pause. The row ends as any row once
// its publish reaches a holder. Which rows are owed, and the events alone that end the debt
// undelivered, are heldMessageOwed's, the one statement of the rule: the role is owed the row
// while its claim is not gone (supervise.Claim.Gone) or is released with an issue that can be
// woken. A row whose debt has ended takes the path above unchanged.
//
// A conflict notice instead waits for the assigned owner's session and can wake its released
// claim while the conflict still applies (conflictRoleMessage and deliverHeld).
func (r *outbox) roleMessage(ctx context.Context, row record.OutboxRow, payload record.RoleMessage) error {
	if r.notices == nil {
		return errors.New("role message executor has no Envoy publisher")
	}
	if payload.Conflict != nil {
		return r.conflictRoleMessage(ctx, row, payload)
	}
	// stopped is the pause of the stop under which the row is owed to its role, and 0 for a row
	// not owed.
	var stopped int64
	if r.supervisor != nil {
		held := r.supervisedClaim(claim.Token(payload.Role))
		var err error
		if stopped, err = r.heldMessageOwed(ctx, row, held); err != nil {
			return err
		}
		if stopped != 0 {
			if turn, parked := parkedLaunch(held); parked {
				return r.parkedWait(turn, fmt.Sprintf("%s's role message for %s, owed to the role since pause %d stopped it, waits for the role's launch, which the wake pacing holds until %s",
					row.Issue, payload.Role, stopped, turn.UTC().Format(time.RFC3339)))
			}
		} else if held.Released() {
			r.log.Info("outbox role message finished undelivered: its role's pod is released, and the message is not worth a wake",
				"row", row.ID, "issue", row.Issue, "role", payload.Role)
			return nil
		}
	}
	err := r.publish(ctx, notify.RoleTopicPrefix+payload.Role, payload.Body, payload.Body, record.OutboxKey(row.ID))
	if errors.Is(err, notify.ErrHolderUnresponsive) {
		// A wait, not a failure: settle logs a wait.ErrWaiting at INFO, then DEBUG, and at WARN
		// from attempt waitWarnAttempts on, rather than ERROR on every attempt, as the notice
		// executor's own unresponsive branch does (notice_exceptions.go).
		return wait.Errorf("%s's role message for %s waits for its holder, whose session the listener reports %s: %w",
			row.Issue, payload.Role, notify.StateUnresponsive, err)
	}
	if stopped != 0 && errors.Is(err, notify.ErrNoHolder) {
		// A wait as well: the role is coming back for the row, the listener reporting its wake
		// beside this answer, or its session is up and has not claimed the role's topic yet. It is
		// routine (routineWaiting): the role's return ends it, or one of the debt's end events
		// (heldMessageOwed) does, so nobody has to act on it, and a return that outlasts the
		// backoff's climb to its cap, about two minutes, would otherwise be logged as a warning at
		// every attempt from the seventh (waitWarnAttempts).
		return routineWaiting{err: wait.Errorf("%s's role message for %s waits for the role's session to hold its topic: pause %d stopped the role, which is coming back or has not claimed its topic yet: %w",
			row.Issue, payload.Role, stopped, err)}
	}
	var refused notify.ErrRefusedByHolder
	var denied notify.ErrPublishDenied
	switch {
	case errors.Is(err, notify.ErrNoHolder):
		r.log.Info("outbox role message finished undelivered: its role has no live holder, or its claim records a session it does not hold",
			"row", row.ID, "issue", row.Issue, "role", payload.Role, "error", err)
		return nil
	case errors.As(err, &refused):
		r.log.Info("outbox role message finished undelivered: its role's holder does not advertise the delivery mode",
			"row", row.ID, "issue", row.Issue, "role", payload.Role, "holder", refused.Holder)
		return nil
	case errors.As(err, &denied):
		r.log.Error("outbox role message finished undelivered: the listener's own NATS grant denied the forward",
			"row", row.ID, "issue", row.Issue, "role", payload.Role, "denial", denied.Message)
		return nil
	}
	if err != nil {
		return fmt.Errorf("publish %s's message to role %s: %w", row.Issue, payload.Role, err)
	}
	return nil
}

// heldMessageOwed is the held role message's debt, and the one statement of it (R4 of
// dispatch://INFRA-3759, roleMessage): the pause of the stop under which role message row is owed
// to the role of claim view, and 0 where it is not owed. A row a pause held
// (record.OutboxRow.HeldByPause) for a role a pause stopped, the claim's newest stop that ended
// `stopped` (store.StoppedByAPause), whichever pause made that stop and whichever held the row,
// stays owed until the role holds its topic and the row's publish reaches it. The debt ends
// undelivered on these events alone:
//
//  1. a pod release of the issue recorded after that stop, or a release of it whose teardown gave
//     up on its record after that stop (store.StoppedByAPause);
//  2. a takeover suspension: the claim suspended by any source but the release, an operator's,
//     the daemon's and a root's own exit among them;
//  3. a failure;
//  4. a retirement;
//  5. the issue leaving Legion's work: a released claim is owed only
//     while its issue can be woken (wakeableIssue), as the workflow's wake of a released role
//     reads it (workflow.wakeReleased).
//
// Events 2 to 4 leave the claim gone (supervise.Claim.Gone) and not released; every claim not
// gone, launch_uncertain among them, is on its way back or live. A later stop of the role that is
// still open, or that ended cancelled, taken over or failed, changes nothing; a later stop that
// ended `stopped` carries the debt itself, under its own pause and with its own pod-release
// comparison. A claim this daemon does not supervise has the zero view, whose issue is empty, and
// answers 0.
func (r *outbox) heldMessageOwed(ctx context.Context, row record.OutboxRow, view supervise.ClaimView) (int64, error) {
	if row.HeldByPause == 0 || view.Issue == "" {
		return 0, nil
	}
	if view.Gone() && !view.Released() {
		return 0, nil
	}
	pause, err := r.trees.StoppedByAPause(ctx, r.project, view.Issue, view.Token)
	if err != nil || pause == 0 {
		return 0, err
	}
	if view.Released() {
		if _, wakeable, err := r.wakeableIssue(ctx, view.Issue, view.Token); err != nil || !wakeable {
			return 0, err
		}
	}
	return pause, nil
}

// phaseEnded publishes the message of a phase-ended row (record.PhaseEnded) to the Envoy topic of
// the worker whose phase the admission pass ended when it moved a parent into awaiting_children
// (workflow's StopForChildren), the claim of that role on the row's issue, and to nothing else. It
// is no architect notice: it carries one sentence of the daemon's own rather than a Notice, waits
// behind no other row of its issue (its own lane, record.LaneRoleMessage), and its recipient is the
// role the workflow named rather than whichever architect owns the issue. The message stops nothing
// it reaches: pi-envoy hands it to an Oh My Pi session at its next model turn and ends a running
// wait, the Claude Code bridge puts it in that session's inbox, and the role's turn, jobs and
// process run on.
//
// The row publishes with keep and names no source session, through the flow it shares with a hook
// prompt (publishKeptToRole, which says what each answer does to the row). A listener before
// cybermonklabs/legion#5412 answers a topic with no live holder kept: it holds the message on the
// role's kept lane for one hour and hands it to the next session that holds the role live in that
// hour, and the row ends with one log line, since the listener is then the message's keeper. A
// listener from that change on refuses to keep a publish that names no source session, since no
// sender would be told if the copy expired, and answers notify.ErrNoHolder with nothing kept, so
// the row is the message's keeper and waits, tried again on its backoff, as a hook prompt's row
// does. That is what reaches a released role: the row's first attempt wakes the role's pod and
// waits, and the attempts after the resume has launched publish, the first of them before the
// woken session has claimed the role, and one after it delivers. The row's end, a claim that
// failed or was retired or an hour that passed with no wake coming (keptRoleMessageEnded), ends
// the row with the Info line "outbox phase-ended message finished undelivered: no live session
// holds the role" and the end's why, and no message on the issue names it, as one names an
// undelivered hook prompt: the role's next task from the daemon names its phase anyway.
//
// The row is not held for a holder as an architect's notice is held: publishKeptToRole says why a
// kept copy or a waiting row can reach a later round's session and what bounds it, and the phases
// the message names tell its reader which round it was for.
//
// The three answers of the confirmed publish route are different failures and keep the ordinary
// retry: a holder that did not confirm in time (notify.ErrNotDelivered) can take it on the next
// attempt, a holder that does not advertise the delivery mode (notify.ErrRefusedByHolder) can be
// replaced by another session on the role, and a forward the listener's own NATS grant denies
// (notify.ErrPublishDenied) goes through once an operator changes that grant.
func (r *outbox) phaseEnded(ctx context.Context, row record.OutboxRow, payload record.PhaseEnded) error {
	if r.notices == nil {
		return errors.New("phase-ended executor has no Envoy publisher")
	}
	token, err := roleToken(r.project, row, payload.Role)
	if err != nil {
		return err
	}
	fields := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "from", payload.From, "to", payload.To}
	ended, err := r.publishKeptToRole(ctx, row, token, keptRoleMessage{
		what: "the phase-ended message", subject: "the end of " + row.Issue + "'s " + string(payload.From) + " phase",
		who: "the role", after: "the phase ended", took: "the message", role: payload.Role, message: payload.Message(row.Issue),
		kept: "outbox phase-ended message finished: the listener keeps it for the role's next holder", fields: fields,
	})
	if ended != nil {
		r.log.Info("outbox phase-ended message finished undelivered: no live session holds the role", append(fields, "why", ended.why)...)
		return nil
	}
	return err
}

// retireStoppedTask runs a `retire_task` row (record.SuperviseRequest): the admission pass's move
// of a parent into awaiting_children stopped the phase its worker was in (workflow's
// StopForChildren), and the task that worker's claim holds for that phase goes
// (supervise.Machine.RetireStoppedTask), so no relaunch, fresh session or wake during the wait,
// and no send after the return to that same phase, carries the stopped phase's work. It stops
// nothing and starts no phase. The one prompt it can lead to is the claim's untold record of what
// its last let-go ended, sent alone in place of the retired task that would have carried it
// (supervise's relaunchAfterDrop).
//
// A row of an earlier run finishes without acting, as every supervise row of one does, at the
// generation check supervise makes before it hands the row here. The phase is not fenced: the
// row names the phase the issue has left, and the machine retires only a task of that phase, that
// run and an entry no later than the row's, so the task of the return's own start is never one it
// takes. A claim this daemon does not supervise holds no task to retire. A task on its way to the
// agent keeps the row (supervise.ErrTaskSending, a wait), which runs again once the send has
// settled.
func (r *outbox) retireStoppedTask(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, token claim.Token) error {
	machine, found := r.supervisor.Machine(token)
	if !found {
		return nil
	}
	retired, err := machine.RetireStoppedTask(ctx, payload.Phase, payload.Generation, payload.Entry)
	if err != nil {
		return fmt.Errorf("retire the %s task of %s's %s: %w", payload.Phase, row.Issue, payload.Role, err)
	}
	r.log.Info("outbox retired the task of a stopped phase", "row", row.ID, "issue", issue.Key, "role", payload.Role,
		"phase", payload.Phase, "entry", payload.Entry, "held", retired)
	return nil
}

// retireLookTask runs a `retire_look` row (record.SuperviseRequest): the workflow ended a look of
// the issue's production check — a report of it, its bound, a hold its start met, a failed claim,
// a close of the check, a re-entry or a re-admission of its issue (workflow's retireLook) — and the
// task of that look goes from the claim of the check's role (supervise.Machine.RetireLookTask), in
// whatever state that claim stands, suspended and failed included. It stops nothing and starts
// nothing. The machine's look fence alone decides: the claim's pending task goes only when it is
// that look's and its look no longer holds (record.LookHolds), a task a turn has taken is left to
// that turn's end, and every other task stays where it is. A Reported row also counts the look
// served by the claim and starts its prompt budgets again, whatever the claim holds.
//
// A claim this daemon does not supervise holds no task to retire, and the row finishes. A task
// on its way to the agent keeps the row (supervise.ErrTaskSending, a wait), which runs again once
// the send has settled. The lines name the look by its number alone, never the look id or the
// task (R3 of dispatch://INFRA-3518).
func (r *outbox) retireLookTask(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, token claim.Token) error {
	machine, found := r.supervisor.Machine(token)
	if !found {
		r.log.Info("outbox look retirement finished without acting: this daemon supervises no claim of the check's role", "row", row.ID,
			"issue", issue.Key, "role", payload.Role, "look", payload.CheckLook)
		return nil
	}
	look := supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}
	retired, err := machine.RetireLookTask(ctx, look, payload.Reported)
	if err != nil {
		return fmt.Errorf("retire the task of look %d of %s's production check from its %s: %w", payload.CheckLook, row.Issue, payload.Role, err)
	}
	r.log.Info("outbox ran the retirement of an ended production check look's task", "row", row.ID, "issue", issue.Key, "role", payload.Role,
		"look", payload.CheckLook, "reported", payload.Reported, "retired", retired)
	return nil
}

// hookPrompt publishes the words of a hook-prompt row (record.HookPrompt) to the Envoy topic of
// the role the deployment's hook named, the claim of that role on the row's issue, and to nothing
// else. The row is the daemon's own facts of the firing — the hook, the move back and the counts —
// and then the deployment's own words for the round that move back opened, unchanged
// (record.HookPrompt.Message). It rides the role-message lane (record.LaneRoleMessage), so it
// waits behind no other row of its issue and reaches the role while that round is the round the
// role works. It stops nothing it reaches: the session takes it at its next model turn, and the
// role's turn, jobs and process run on.
//
// The row publishes with keep and names no source session, since the daemon is none, through the
// flow it shares with a phase-ended message (publishKeptToRole, which says what each answer does
// to the row). A listener that keeps such a publish for a role no live session holds answers it
// kept, holding the prompt on the role's kept lane for one hour for the next session that holds the
// role live, and the row ends with one log line, the listener being the prompt's keeper. A listener
// that refuses to keep it — the Envoy listener keeps nothing for a publish naming no source
// session, since no notice of an expired copy could reach its sender — answers notify.ErrNoHolder,
// and the row is then the prompt's keeper: it waits on its backoff while a session of the role can
// still come within keptRoleMessageHoldBound of the row's making, or while a wake of the role is
// coming. Its end, a claim that failed or was retired or an hour that passed with no wake coming
// (keptRoleMessageEnded), is a failure no retry repairs, which finishes the row undelivered with a
// message on the issue (permanentRefusal, finishRefused, tellHookPromptUndelivered). A released
// role's woken session is the next holder either way: the row's first attempt wakes the pod and
// waits, and the attempts after the resume has launched publish, the first of them before the
// woken session has claimed the role.
//
// The hook wrote its words for this round, and nothing repeats them: the move back they were
// written for has been made, and no later task of the daemon's carries them, so the kept copy or
// the row is the prompt's one keeper. An unheld topic is besides the ordinary state for a role an
// issue has never had — the deployment's default hook writes a row for the reviewer, and the work
// of an issue may never have reached one — so a reviewer started inside the hour can be handed an
// earlier round's prompt: publishKeptToRole says why that is intended and what bounds it, and the
// move back and the counts the prompt names tell its reader which round it was for.
//
// The three answers of the confirmed publish route are different failures and keep the ordinary
// retry: a holder that did not confirm in time (notify.ErrNotDelivered) can take the prompt on the
// next attempt, a holder that does not advertise the delivery mode (notify.ErrRefusedByHolder) can
// be replaced by another session on the role, and a forward the listener's own NATS grant denies
// (notify.ErrPublishDenied) goes through once an operator changes that grant.
func (r *outbox) hookPrompt(ctx context.Context, row record.OutboxRow, payload record.HookPrompt) error {
	if r.notices == nil {
		return errors.New("hook prompt executor has no Envoy publisher")
	}
	token, err := roleToken(r.project, row, payload.Role)
	if err != nil {
		return err
	}
	ended, err := r.publishKeptToRole(ctx, row, token, keptRoleMessage{
		what: "the hook prompt", subject: "the " + payload.Hook + " hook's prompt for " + row.Issue,
		who: "the " + string(payload.Role), after: "the hook fired", took: "it", role: payload.Role, message: payload.Message(row.Issue),
		kept:   "outbox hook prompt finished: the listener keeps it for the role's next holder",
		fields: []any{"row", row.ID, "issue", row.Issue, "hook", payload.Hook, "role", payload.Role, "count", payload.Count},
	})
	if ended != nil {
		return ended
	}
	return err
}

// updateAsk publishes an update round's ask (record.UpdateAsk) to the Envoy topic of the role the
// row names, the claim of that role on the row's issue, and to nothing else. The text is the
// sweep's, built for the round when it opened (supervise.UpdateTask), and it reaches a worker and
// the issue's architect alike: every role whose process runs in the pod loses that process when
// the round replaces the pod. It rides the role-message lane (record.LaneRoleMessage), so it
// waits behind no architect notice of its issue.
//
// It wakes nothing, where mergeQueueRemoval and mergeForwardMessage call wakeForDelivery first,
// and phaseEnded and hookPrompt its body, deliveryWake, through publishKeptToRole. The round does
// not ask a claim the daemon suspended (its own rule, a root's exit, an idle release, or an unknown
// source), and does not wait for it (dispatch://INFRA-4109 R1, the sweep's roundAsks). A claim a
// project's pause stopped is the one exception while the pause still keeps it (the sweep's
// podHolds.owes, roundClock.passesOver): the pause suspends it as released, and the round waits
// for it and the sweep asks it once its agent is ready.
// A row the sweep queued before any such suspension still runs, so the machine refuses the ask of
// every claim the daemon suspended, a claim the pause stopped included, before any publish
// (supervise.Machine.PublishUpdateAsk answers UpdateAskSuspended), and the row finishes with one
// line of its own. A publish would go to a role with no holder, and the Envoy listener raises a
// role wake for every publish to a role with no holder (packages/envoy/cmd/listener/confirmed.go,
// roleSend.noHolder). That wake would bring back a pod that an idle release took, or a role that
// the pause stopped, and the round brings back neither.
//
// An outbox row cannot be withdrawn, and the round it names can end while the row waits. So the
// row reads the claim before it publishes, through the machine's view as every other read of a
// claim here does (supervisedClaim), and finishes without a publish where the claim no longer
// records the row's round: the round ended, another round replaced it, or this daemon no longer
// supervises the claim. A role is never asked about a round that is not its own.
//
// The publish and the claim's ask mark are one step of the claim's machine
// (supervise.Machine.PublishUpdateAsk), whose comment holds the order and why it neither loses an
// ask nor gives one twice. In short: the machine's lock is taken without waiting, the claim is
// read under it, the ask is published, and the claim is marked asked only once the publish
// reached a session, all before the row can end. A machine whose lock is held is a wait: this
// issue's role-message lane runs one row at a time (record.LaneKey), and a Sandbox relaunch holds
// that lock for minutes, so waiting for it would hold every role message of this issue behind one
// decision. The row keeps its place, nothing was published, and its next attempt is the first
// publish. A claim an earlier ask of the round already reached is published nothing, so a second
// row of one round asks no role twice. A claim that holds an answer of the round is published
// nothing either (supervise.Machine.PublishUpdateAsk answers UpdateAskAnswered), and the row
// finishes with one line of its own: the sweep read the claim before the row ran, and the role
// answered in between. A claim the daemon suspended after it answered ends there too, on that
// line, rather than at UpdateAskSuspended.
//
// A topic with no live holder (notify.ErrNoHolder) is logged on one line and ends the row with
// nothing marked: the ask is lost, not given, and the sweep's next reading of the round asks the
// claim again (askRound). The round waits for every claim it asks until its bound, and a claim
// the ask never reached has nothing to answer: a fresh session that has not claimed its topic yet
// is the ordinary case, and a mark that counted such an ask as given held BET-1291's and BET-690's
// rounds for hours on 2026-11-17 (dispatch://INFRA-4109 R4). Every other failure of the publish
// keeps the ordinary retry, as hookPrompt's does: a holder that did not confirm in time, one that
// does not advertise the delivery mode, and a forward the listener's own NATS grant denies can
// each go through on a later attempt. A mark the store did not take keeps the row too, and the
// next attempt writes it and publishes nothing.
func (r *outbox) updateAsk(ctx context.Context, row record.OutboxRow, payload record.UpdateAsk) error {
	if r.notices == nil {
		return errors.New("update ask executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return errors.New("update ask executor has no claim supervisor")
	}
	token, err := roleToken(r.project, row, payload.Role)
	if err != nil {
		return err
	}
	machine, found := r.supervisor.Machine(token)
	if current := r.supervisedClaim(token).UpdateRound; !found || current != payload.Round {
		r.updateAskLeftRound(row, payload, token, current)
		return nil
	}
	topic := notify.RoleTopicPrefix + string(token)
	fields := []any{"row", row.ID, "issue", row.Issue, "round", payload.Round, "pod", payload.Pod, "claim", string(token), "role", payload.Role, "topic", topic}
	outcome, err := machine.PublishUpdateAsk(ctx, payload.Round, func(ctx context.Context) (bool, error) {
		return r.publishToRole(ctx, row, topic, payload.Message(row.Issue),
			"outbox update ask finished undelivered: no live session holds the role", fields...)
	})
	switch {
	case errors.Is(err, supervise.ErrMachineBusy):
		return wait.Errorf("the ask of round %s for %s waits for its %s's machine, whose lock is held; nothing is published yet: %w",
			payload.Round, row.Issue, payload.Role, err)
	case err != nil && (outcome == supervise.UpdateAskDelivered || outcome == supervise.UpdateAskAlreadyDelivered):
		return fmt.Errorf("the ask of round %s for %s reached its %s, and the claim write that marks it asked is not made yet: %w",
			payload.Round, row.Issue, payload.Role, err)
	case err != nil:
		return fmt.Errorf("publish the ask of round %s for %s to its %s: %w", payload.Round, row.Issue, payload.Role, err)
	}
	switch outcome {
	case supervise.UpdateAskDelivered:
		r.log.Info("outbox update ask published to the role topic", fields...)
	case supervise.UpdateAskAlreadyDelivered:
		r.log.Info("outbox update ask finished without a publish: an earlier ask of its round reached the role", fields...)
	case supervise.UpdateAskOutOfRound:
		r.updateAskLeftRound(row, payload, token, machine.View().UpdateRound)
	case supervise.UpdateAskSuspended:
		r.log.Info("outbox update ask finished without a publish: the daemon suspended the claim", fields...)
	case supervise.UpdateAskAnswered:
		r.log.Info("outbox update ask finished without a publish: the role has answered its round", fields...)
	}
	return nil
}

// updateAskLeftRound is the one line of an update-ask row that finishes without a publish because
// the claim no longer records the row's round, current being the round it records now.
func (r *outbox) updateAskLeftRound(row record.OutboxRow, payload record.UpdateAsk, token claim.Token, current string) {
	r.log.Info("outbox update ask finished without a publish: the claim no longer records its round",
		"row", row.ID, "issue", row.Issue, "round", payload.Round, "pod", payload.Pod, "current", current, "claim", string(token), "role", payload.Role)
}

// roleToken is the claim of role on the row's issue in project, whose Envoy topic a role message
// of the row is published to (publishToRole and publishKeptToRole, under notify.RoleTopicPrefix).
func roleToken(project string, row record.OutboxRow, role claim.Role) (claim.Token, error) {
	token, err := claim.NewToken(project, row.Issue, role)
	if err != nil {
		return "", fmt.Errorf("the %s of %s: %w", role, row.Issue, err)
	}
	return token, nil
}

// publishToRole publishes message to topic, the Envoy topic of one role's claim
// (notify.RoleTopicPrefix and the claim's token), under the row's own key, so a retried row is one
// delivery. It is updateAsk's publish, with keep: false; phaseEnded and hookPrompt publish with
// keep through publishKeptToRole, which also says how each executor that publishes to a role's
// topic answers the publisher.
//
// A topic with no live holder (notify.ErrNoHolder) ends the row: noHolder is logged at Info with
// fields, and the answer is false with no error. Every other failure is returned as the
// publisher gave it, and the row keeps its retry. The answer is true when the publisher took the
// message.
func (r *outbox) publishToRole(ctx context.Context, row record.OutboxRow, topic, message, noHolder string, fields ...any) (bool, error) {
	err := r.publish(ctx, topic, message, message, record.OutboxKey(row.ID))
	if errors.Is(err, notify.ErrNoHolder) {
		r.log.Info(noHolder, append(fields, "error", err)...)
		return false, nil
	}
	return err == nil, err
}

// controllerNotice publishes a controller notice row (record.ControllerNotice) to the role topic
// of the daemon's own project's controller (notify.RoleTopicPrefix and claim.ControllerToken), and
// to nothing else: the Notice it is, under the row's own key. It is of the run and phase entry of
// the row's issue when it was queued, as an architect's notice is, and its delivery reads the run
// alone (record.LateAt): one of an earlier run finishes unpublished at run's fence check
// (fencedHere, outlived), before this is reached. A row keyed by the project, or by an issue the
// daemon records nothing of, names the first fence and is never late. Every kind goes there, and
// the daemon writes only the kinds named here (#4065): a root in triage handed to Legion
// (`triage`, admission); the slot wakes admission sends through wakeController, `slot-free` and
// `todo`, on which the controller runs its prioritization pass and its deployment's intake, and
// `tick`, its periodic wake (admit.Admission.wakeController and its callers say when; the tick
// alone carries `openCapabilities`, the deployment capabilities with no decision,
// admit.Admission.ReportCapabilities); a tree of the project that has stopped (`tree-stalled`,
// admit's tellStalledTrees, once for each stall); a root whose own architect is not taking the
// work the daemon states it is owed (`architect-stalled`, admit's wakeStalledArchitects, once for
// each arm and run of its tree); a person's decision on a tree Legion is not running
// (`parked-decision`, the outbox's parkDecision and workflow's relayParkedDecision); a hold the
// tree's architect escalated (`held` with reason `escalated`, workflow's retryOrEscalate); the
// failed claim of the architect of an issue that holds its own gate while that issue is not done
// (`worker-died`, workflow's claimFailed), and the stall of that architect whose replacement
// failed its claim over a stop the runtime did not confirm (`worker-stalled`, the daemon's
// enqueueStallNotice), both because every other notice of the tree reaches that architect; a
// notice of an issue pod's disk whose owning architect will not hold its role again
// (`workspace-kept` and `workspace-taken`, the outbox's tellControllerOfKeptPod); an issue whose
// pod an update round cannot replace (`update-stalled`, the daemon's reconcilePodUpdates); a start
// the session store could not answer (`session-store-fault`, workflow's sessionStoreFault); a
// claim whose turns keep ending in a provider error (`provider-errors`, supervise's
// tellOfProviderErrors), which the issue's architect is told as well, unless the run is the own
// architect's of an issue that holds its own gate (supervise.Claim.HoldsGate), and a child's own
// architect's run is told to the architect above that child; a claim write the store refused for
// good (`claim-write-refused`, workflow's claimWriteRefused), once for each claim, generation,
// SQLSTATE and constraint, which reaches the architects a `provider-errors` notice reaches; a fail
// recorded on an issue that this release closed on its checks (`closed-check-failed`, workflow's
// tellClosedCheckFailed), which the controller routes as it routes any defect; an issue whose
// next changes reached the count the owning architect is told of (`next-change-count`, workflow's
// tellChangeCount), which that architect is told as well; one of
// the controller's own programs its pod's memory guard ended (`memory-guard-kill`, workflow's
// controllerMemoryGuardKill, once for each kill); the first refusal in a daemon run of the
// daemon's own token by Dispatch's status scope or its check of a publication of role holders
// (`status-scope`, the daemon's outbox, which no architect is told, since no architect can give
// the daemon a token); the messages the intake gave up, counted in one notice that waits a minute
// for the give-ups after its first (`intake-gave-up`, record's Postgres.GiveUpIntakeMessage),
// which the controller replays or discards (its replay_give_up and discard_give_up); and the
// operator's pause and resume of the project (`project-paused` and `project-resumed`,
// record.ProjectPause, queued in the store's Pause and Resume), of which the controller's own
// pause or resume tells it nothing. A free slot alone is no reason for the controller to take an
// issue: work reaches Legion only when a person hands it over or a role reports a clear defect the
// controller files (skill://legion-controller, "Free slots").
//
// A relay of a person's changes request (record.ChangesRequest) is asked first whether its
// publish is still owed (stillOwed): the relay asked when it wrote the row (parkDecision), but the
// row waits here for as long as the registered controller session does not hold the controller's
// role live (controllerHolds, below), and an approval that lands meanwhile would reach the
// controller as a request to act on. The read asks of the decision the row carries
// (record.RelayParkedDecision). A row deleted under its lease, which is what a clear of its
// generation does to a request the person's approval followed, and a request the approval followed
// each finish with nothing published and one line, the second naming the approved version. A
// request a clear found standing keeps its row while the clear deletes its gates, so that row is
// asked of the gates as they stand when it runs. One window is left, as in deliverNotice: an
// approval that commits between that read and the publish, which reaches the controller after the
// request it answered. Every other notice, a kept decision of any other kind among them, is
// published as it is, with no read.
//
// The notice is published only once the session that holds the project's controller registration
// is the controller role's live holder at the listener (controllerHolds), and without keep. Until
// then the row waits on its backoff, with no time bound, and a row that waited is published once
// the registered controller session holds the controller's role live, whatever its age. The rules
// that decide whether a controller row is written at all while no controller is registered stay
// with their writers (admit's wakeController, the pause's notice).
//
// The listener resolves the role at the publish itself (sendToRole,
// packages/envoy/cmd/listener/confirmed.go): it stores the notice on the live holder's own agent
// subject, which that session's consumer follows from its first registration, and answers 200,
// which finishes the row. The 200 is the stream's word that it stored the forward, not the
// holder's that it read it. A session that still holds the role reads it from its backlog, and a
// session that comes back under the same id after its process ended reads it there too. Once the
// role is another session's or no one's, the listener copies the role messages that session did
// not read to the role's kept lane, which hands each to the role's next live holder within the
// hour (packages/envoy/cmd/listener's role_takeover.go and role_keep.go); a session that takes the
// role while the old session's claim still stands is handed the old session's unread role
// messages of the hour before its claim. A kept-lane or takeover copy keeps the event id of the
// forward it copies, which the controller's plugin dedupes a copy on. The one loss left: a notice
// stored for a session whose claim the role claim reaper frees before any session takes the role,
// and that never comes back, reaches no one, and the next controller reads holds from the
// daemon's state at its start (`legion state` and Dispatch).
//
// A role with no live holder at the moment of the publish — a holder whose registration passed
// the live window since controllerHolds read it, or a role no session claims any more — is
// answered 404 and stored for nobody (keep false: notify.ErrHolderUnresponsive or
// notify.ErrNoHolder), and the row waits, as it waits on controllerHolds. Under `controller:
// daemon` the publish is also held to the launched controller claim's session (heldTopic), whose
// refusal, notify.ErrNoHolder, is the same wait: an operator's settle of that claim's name lets the
// next attempt through. Each wait is logged by settle as a wait, never as an Error at every
// attempt; controllerHolds says which of them turn into a warning.
//
// The topic the daemon published controller notices to before dispatch://INFRA-1585,
// notifications.legion.<project>.controller, is still readable at the listener for the daemons of
// other projects at earlier releases; this daemon publishes nothing there.
func (r *outbox) controllerNotice(ctx context.Context, row record.OutboxRow, payload record.ControllerNotice) error {
	if r.notices == nil {
		return errors.New("controller notice executor has no Envoy publisher")
	}
	if _, asks := record.ChangesRequest(payload); asks {
		read := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
		err := store.TransactWith(ctx, r.pool, read, func(ctx context.Context, tx pgx.Tx) error {
			return r.stillOwed(ctx, tx, row, payload)
		})
		args := []any{"row", row.ID, "issue", row.Issue, "root", payload.Root, "ref", payload.Ref,
			"version", payload.Version}
		var superseded changesSuperseded
		switch {
		case errors.Is(err, errNoticeRowGone):
			r.log.Info("outbox relayed changes request finished without publishing: "+
				"its row was deleted under its lease", args...)
			return nil
		case errors.As(err, &superseded):
			r.log.Info("outbox relayed changes request finished without publishing: "+
				"the person's approval followed it", append(args, "approved", superseded.approved)...)
			return nil
		case err != nil:
			return fmt.Errorf("read whether the changes request relayed for %s is still the "+
				"person's word: %w", row.Issue, err)
		}
	}
	role := claim.ControllerToken(r.project)
	if err := r.controllerHolds(ctx, row, role); err != nil {
		return err
	}
	topic := notify.RoleTopicPrefix + string(role)
	err := r.publish(ctx, topic, noticeSummary(payload.Kind, row.Issue), record.Notice(payload), record.OutboxKey(row.ID))
	switch {
	case errors.Is(err, notify.ErrNoHolder), errors.Is(err, notify.ErrHolderUnresponsive):
		return wait.Errorf("the controller notice for %s waits for a live holder of %s: %w", row.Issue, role, err)
	case err != nil:
		return fmt.Errorf("publish the controller notice for %s to %s: %w", row.Issue, topic, err)
	}
	return nil
}

// controllerHolds is nil once the session that holds the project's controller registration is
// the live holder of role, the controller's role, at the Envoy listener (GET /v1/roles/<role>,
// notify.HTTPPublisher.RoleHolder), and a wait until then: no controller registered, a role no
// session claims, a holder the listener reads unresponsive or gone, or a holder that is another
// session than the registered one. A controller registers with the daemon before it claims its
// role (packages/pi-legion's controller-session.ts), so a fresh controller's notices wait the
// seconds its start takes. A read the listener did not answer, and one it refuses however often it
// is asked (notify.RoleLookupRefused), fail the attempt, which the row retries.
//
// The wait on a registered controller is the one settle logs at INFO, then DEBUG, and at WARN from
// attempt waitWarnAttempts on, which is the operator's sign that a registered controller does not
// hold its role. The wait on a project with no controller registered stays at DEBUG after its first
// attempt (routineWaiting): the controller liveness sweep already says so once per boot timeout
// (watchController, controllerNotRegistered), and every waiting row of such a project would
// otherwise repeat it each minute. Both retry on the outbox's own backoff (outbox.retry,
// record.RetryBackoff: one second, doubling to
// RetryBackoffMost, 64 s), and that cadence comes from what it waits on: a controller claims its
// role within the seconds its own start takes after its registration answers, which the first
// short retries catch; past that, a holder comes only when a controller session comes back or an
// operator starts a new one, which the 64 s cap waits for at one row read and one listener read a
// minute, so a notice reaches such a controller at most 64 s after it claims the role, and a row
// no controller holds never spins. The wait holds nothing else of the issue behind it: a
// controller notice is a board row, and the outbox holds a due row back only behind an older
// status write or branch of its issue (record's outboxInOrder) or a running lifecycle row
// (outboxLaneFree), so the issue's status writes, messages, other notices and lifecycle rows run
// as they come due.
func (r *outbox) controllerHolds(ctx context.Context, row record.OutboxRow, role claim.Token) error {
	if r.pool == nil || r.records == nil {
		return errors.New("controller notice executor has no store to read the registered controller from")
	}
	var session string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		session, err = r.records.ControllerSession(ctx, tx, r.dispatchProject)
		return err
	}); err != nil {
		return fmt.Errorf("read the controller session the controller notice for %s is for: %w", row.Issue, err)
	}
	if session == "" {
		return routineWaiting{err: wait.Errorf("the controller notice for %s waits for a controller to register", row.Issue)}
	}
	holder, state, err := r.notices.RoleHolder(ctx, string(role))
	if err != nil {
		return fmt.Errorf("read the holder of %s before the controller notice for %s: %w", role, row.Issue, err)
	}
	if holder != session || state != notify.StateLive {
		return wait.Errorf("the controller notice for %s waits for controller session %s to hold %s live (the listener names %s): sent before then, it reaches no live controller",
			row.Issue, session, role, holderNamed(holder, state))
	}
	return nil
}

// holderNamed is how a wait names the holder the listener answered for a role: the session and
// its state, or no holder at all.
func holderNamed(holder, state string) string {
	if holder == "" {
		return "no holder"
	}
	return fmt.Sprintf("holder %s, %s", holder, state)
}

// stateMessageBound is how large one message of the state lane may be as the listener's envelope
// carries it: 900 KB of its encoding as a JSON string (stateCarried), which leaves the envelope's
// own fields far more room than they take under the 1 MiB a NATS server takes whole by default. A
// transaction whose events would pass it is published as consecutive messages, split between
// events (stateEvents).
const stateMessageBound = 900_000

// stateAtLayout is how a state message writes when its transaction committed: RFC 3339 in UTC with
// the microseconds Postgres keeps, every digit written, so the same commit always reads the same.
const stateAtLayout = "2006-01-02T15:04:05.000000Z07:00"

// stateMessage is one message of the project's state lane (notify.StateTopic), whose contract is
// legionStateMessage (packages/contracts/src/legion-api.ts): the state events of one committed
// transaction in sequence order, or a run of them where the transaction's events are too large for
// one message (stateMessageBound). Project is the Dispatch project key and Run the id of the daemon
// run that wrote the rows, each lifted off the rows' payloads, which every row of one transaction
// carries alike; StateID is the id of the store the rows' sequences are counted in
// (record.StatePublication.StateID), read with the rows, which the state route serves as
// `daemon.stateId` (api.DaemonInfo.StateID); FirstSeq and Seq are the first and the last event's
// sequence, which the events run between with no gap; At is when the transaction committed
// (OutboxRow.StateAt), which every row of it shares (stateAtLayout); More is true on every message
// of a split transaction but its last, and absent from that last message and from every
// transaction that fits in one, so a reader applies a transaction's events only once the message
// without it has arrived. Each event is a stateEvent, encoded once: the encoding the message's size
// is counted on is the one published.
type stateMessage struct {
	Project  string            `json:"project"`
	Run      string            `json:"run"`
	StateID  string            `json:"stateId"`
	FirstSeq int64             `json:"firstSeq"`
	Seq      int64             `json:"seq"`
	At       string            `json:"at"`
	More     bool              `json:"more,omitempty"`
	Events   []json.RawMessage `json:"events"`
}

// stateEvent is one event of a stateMessage: one state row's payload with its project and run taken
// off, its sequence (OutboxRow.StateSeq) put on, and the kind the contract names it by. A change
// (record.StateChange) names its issue and each field the write moved; an admission
// (record.StateAdmission) carries the judged admission block (record.AdmissionBlock, including
// `p0Holders` and without `p0Bound`, which the state route adds separately); a boot
// (record.StateBoot) carries the settings and the schema version stateevent.Boot names.
type stateEvent struct {
	Seq           int64                     `json:"seq"`
	Kind          string                    `json:"kind"`
	Issue         string                    `json:"issue,omitempty"`
	Changes       []record.StateFieldChange `json:"changes,omitempty"`
	Admission     json.RawMessage           `json:"admission,omitempty"`
	Settings      json.RawMessage           `json:"settings,omitempty"`
	SchemaVersion *int64                    `json:"schemaVersion,omitempty"`
}

// stateEventOf is row's event, encoded, and the project and the run its payload names.
func stateEventOf(row record.OutboxRow, payload record.OutboxPayload) (json.RawMessage, string, string, error) {
	var event stateEvent
	var project, run string
	switch value := payload.(type) {
	case record.StateChange:
		event = stateEvent{Kind: "change", Issue: value.Issue, Changes: value.Changes}
		project, run = value.Project, value.Run
	case record.StateAdmission:
		event = stateEvent{Kind: "admission", Admission: value.Admission}
		project, run = value.Project, value.Run
	case record.StateBoot:
		version := value.SchemaVersion
		event = stateEvent{Kind: "boot", Settings: value.Settings, SchemaVersion: &version}
		project, run = value.Project, value.Run
	default:
		return nil, "", "", fmt.Errorf("outbox row %d is a %T, which is no state event", row.ID, payload)
	}
	event.Seq = row.StateSeq
	encoded, err := json.Marshal(event)
	if err != nil {
		return nil, "", "", fmt.Errorf("encode the state event of outbox row %d: %w", row.ID, err)
	}
	return encoded, project, run, nil
}

// stateCarried is how many bytes encoded takes as the payload of the listener's envelope, a JSON
// string: encoding/json writes no control character and no raw <, > or & (it escapes them in every
// string and raw value), so writing its output as a string escapes exactly its quotes and its
// backslashes, each into two bytes.
func stateCarried(encoded []byte) int {
	return len(encoded) + bytes.Count(encoded, []byte{'"'}) + bytes.Count(encoded, []byte{'\\'})
}

// stateEvents publishes the state events of head's transaction, from head's own on, on the
// project's state topic (stateMessage, notify.StateTopic): as one message where they fit, and split
// as below where they do not. head is the project's lowest unfinished state row, the only one its
// lane can claim (record.Store's outboxInOrder): every state row of the project carries the bare
// Dispatch project key as its issue and runs on that one lane (record.LaneState).
// The rows that committed with head (record.Store.StateRowsAfter) hold the sequences that follow
// its own, and ride beside it, so Dispatch takes a transaction's events together and collapses a
// field one fact wrote twice (a pass's slot release and grant) to the value that committed. A
// transaction whose events pass stateMessageBound is split between events: the message ends before
// the event that would pass it, carrying `more`, and the rows after it are the next message, whose
// first row the lane claims once this message's rows are finished; the message that takes the
// transaction's last row carries no `more`, so a reader holds a split transaction's events until
// that message arrives. The head's event goes out whatever its size, so a row too large for any
// message is refused by the listener and dropped rather than held (finishRefused), and its event
// reaches Dispatch at the next whole read of the project. The store id every message carries
// (record.Store.StatePublication) is read in the transaction that reads the rows, from the counter
// row the head's own commit stepped, so it is there for any row the lane can claim.
//
// The message's key is the head's own (record.OutboxKey), so a message published again after a
// failed finish is one the stream already holds. Once the listener has taken it, head and the rows
// published beside it are finished in one transaction fenced on head's lease
// (record.Store.FinishStateRows), which is why settle finishes no published state row itself; it
// finishes only a head the listener refused (finishRefused). The other rows are not leased, and
// are finished by their sequences instead: while head is unfinished the lane rule lets no runner
// claim them, and a runner whose lease on head lapsed, and was taken by another, finishes nothing,
// the other runner publishing the same message under the same key. A finish that does not commit
// is the row's failure and head runs again; one cut short by the daemon's stop is recorded on a
// bounded context of its own, as settle's is (settleContext), since the message was published.
//
// A publish that fails returns its error, and settle retries head on the outbox's backoff with its
// sequence, or finishes it, logged, where the listener refuses it the same way however often it is
// sent (permanentRefusal, finishRefused); record.OutboxLane's comment, in its paragraph on
// LaneState, says what each holds of the later rows.
func (r *outbox) stateEvents(ctx context.Context, head record.OutboxRow, payload record.OutboxPayload) error {
	if r.notices == nil {
		return errors.New("state event executor has no Envoy publisher")
	}
	var after []record.OutboxRow
	var published record.StatePublication
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if after, err = r.records.StateRowsAfter(ctx, tx, head); err != nil {
			return err
		}
		published, err = r.records.StatePublication(ctx, tx, head.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("read the state rows committed with outbox row %d: %w", head.ID, err)
	}
	if published.StateID == "" {
		return fmt.Errorf("outbox row %d is a committed state row of %s, and the project's counter holds no store id", head.ID, head.Issue)
	}
	first, project, run, err := stateEventOf(head, payload)
	if err != nil {
		return err
	}
	message := stateMessage{Project: project, Run: run, StateID: published.StateID, FirstSeq: head.StateSeq, Seq: head.StateSeq,
		At: head.StateAt.UTC().Format(stateAtLayout), Events: []json.RawMessage{first}}
	// The message's own fields are counted with the group's last sequence, which no message of the
	// group passes, and with `more`, which a message of the group may carry, so the count is never
	// short of what the message takes.
	frame := message
	frame.Events, frame.More = nil, true
	if len(after) > 0 {
		frame.Seq = after[len(after)-1].StateSeq
	}
	encodedFrame, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("encode the state message of outbox row %d: %w", head.ID, err)
	}
	size := stateCarried(encodedFrame) + stateCarried(first)
	for _, row := range after {
		decoded, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		event, _, _, err := stateEventOf(row, decoded)
		if err != nil {
			return err
		}
		grown := size + 1 + stateCarried(event)
		if grown > stateMessageBound {
			// The rows from this one on are the transaction's next message.
			message.More = true
			break
		}
		message.Events, message.Seq, size = append(message.Events, event), row.StateSeq, grown
	}
	summary := fmt.Sprintf("%s state %d-%d", project, message.FirstSeq, message.Seq)
	if _, err := r.notices.Publish(ctx, notify.StateTopic(r.project), summary, message, record.OutboxKey(head.ID)); err != nil {
		return fmt.Errorf("publish the state events %d-%d of %s: %w", message.FirstSeq, message.Seq, project, err)
	}
	finishCtx, cancel := settleContext(ctx)
	defer cancel()
	if err := store.Transact(finishCtx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishStateRows(ctx, tx, head, message.Seq)
	}); err != nil {
		if errors.Is(err, record.ErrOutboxLeaseLost) {
			// Another runner holds head now, and publishes and finishes the same message.
			return nil
		}
		return fmt.Errorf("finish the state events %d-%d of %s once published: %w", message.FirstSeq, message.Seq, project, err)
	}
	return nil
}

// startRetry is the retry a start row asks of a failed or retired claim (supervise.RequestRetry):
// a new session where the row asks for one, and a decided retry where a person, the controller or
// the issue's architect decided the start (record.SuperviseRequest.Decided: the held phase's retry
// and the start of a promoted root's architect). Every other start of such a claim is one the
// daemon makes by itself, which the machine refuses for a claim held for OpenAI's cyber-policy
// refusal (supervise.ErrHeldForCyberPolicy, heldStartRefused). The retry carries the phase and run
// the row was queued for (work, supervise.StartWork), which the machine judges again under its lock.
func startRetry(token claim.Token, payload record.SuperviseRequest, work supervise.StartWork) supervise.RequestRetry {
	return supervise.RequestRetry{Claim: token, FreshSession: payload.FreshSession, Decided: payload.Decided, Start: work}
}

// retryRefused is a start row's answer to the machine's refusal of its retry (startRetry): the
// refusal of a claim held for OpenAI's cyber-policy refusal is heldStartRefused's to answer, and
// every other is the row's error, as before, naming what the row asked (`retry claim`, `launch
// again the agent of retired claim`), the claim and the refusal.
func (r *outbox) retryRefused(ctx context.Context, row record.OutboxRow, issue record.Issue, payload record.SuperviseRequest,
	machine *supervise.Machine, err error, asked string) error {
	if !errors.Is(err, supervise.ErrHeldForCyberPolicy) {
		return fmt.Errorf("%s %s: %w", asked, machine.Claim().Token, err)
	}
	return r.heldStartRefused(ctx, row, issue, payload, machine.Claim(), err)
}

// heldStartRefused finishes a start row whose retry the machine refused for a claim held for
// OpenAI's cyber-policy refusal, held as it stands. No start of the daemon's own may launch that
// claim's agent again, and nothing the daemon does later lifts the hold, so a row kept would retry
// for ever. The line is an Error, since the claim's role runs no more until a person or the
// issue's architect decides, and it carries the refusal alone, which names the operator's command
// (supervise.Claim.CyberPolicyRefusal).
//
// A start of the issue's phase by the phase worker that works it — the row's phase is the issue's,
// which the fence above holds it to, its role works a running step of the issue at that phase
// (record.Issue.RunsAt, at step the role the plan names), and it is
// no production check's look — is the one start that meets the held claim with the phase waiting
// on it, and nothing would tell anyone: a start of that phase that came by any road but the held
// phase's retry (a todo that brings back a held issue a stop took out of Legion's work, whose
// release starts the held phase's worker at a new entry, workflow's ReturnToWork; the first phase
// of a new run, the architect's backlog, written in Dispatch, and then rerun_child), or a row of
// the held phase's retry that a release before record.SuperviseRequest.Decided wrote. So the
// claim's failure is told to the workflow again, built from the claim as it stands
// (intake.ClaimFailedOf), which holds the issue in that phase and tells its architect (workflow's
// claimFailed), whose retry then starts the agent again in a new session. The fact's event is this
// row's, so a run of the row again applies it once, and admission's repair passes over a held
// claim (admit's owedOf), so no second row of the daemon's own reaches it. Every other start of a
// held claim tells nothing: an architect's, including at admitted, where no step runs; a
// production check's look, which ends at its bound without a report; or the retro after a
// close (RetroRun), which names no phase and also ends at its bound without a report.
func (r *outbox) heldStartRefused(ctx context.Context, row record.OutboxRow, issue record.Issue, payload record.SuperviseRequest,
	held supervise.Claim, err error) error {
	r.log.Error("outbox start finishes without acting: its claim is held for OpenAI's cyber_policy refusal of its session's content, and no start of the daemon's own launches its agent again",
		"row", row.ID, "issue", row.Issue, "role", payload.Role, "phase", payload.Phase, "claim", held.Token, "error", err)
	if payload.CheckLook > 0 || payload.Phase == "" || payload.Phase != issue.Phase || payload.Role == claim.RoleArchitect ||
		!issue.RunsAt(issue.Phase, payload.Role) {
		return nil
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("start-held:%s:%d", held.Token, row.ID),
		intake.ClaimFailedOf(held, r.supervisor.deps.Limits), r.handlers...); err != nil {
		return fmt.Errorf("hold %s, whose %s is held for OpenAI's cyber_policy refusal: %w", issue.Key, payload.Role, err)
	}
	return nil
}

func (r *outbox) supervise(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) error {
	if r.supervisor == nil {
		return errors.New("supervise executor has no claim supervisor")
	}
	// A pause's stop is fenced on its pause alone (pauseStop): it stops every live role of the
	// project whatever the issue's generation, phase or tree, as the pause asked it to.
	if payload.Op == "pause_stop" {
		return r.pauseStop(ctx, row, payload)
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	// The row's claim, read once here (record.SuperviseRequest.ClaimOf), so a claim of another
	// project is refused before any operation acts. pauseStop, dispatched above, reads its own
	// claim on the claim's issue (ClaimIssue).
	token, err := payload.ClaimOf(r.project, row.Issue)
	if err != nil {
		return fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
	}
	// A look's retirement names a look that has ended, of a check that may have closed since or of
	// an issue running again at a later generation, on a claim in any state: it is decided here,
	// above the look's start fence (checkLookHolds) and the generation check below, each of which
	// would finish it unrun. The claim's look fence decides what it retires (retireLookTask).
	if payload.Op == "retire_look" {
		return r.retireLookTask(ctx, row, payload, issue, token)
	}
	// A check start (CheckLook) runs after the close: its issue holds no phase and its generation
	// may be a later run's, so it is fenced on the open check — the instance the row names — its
	// look and the look's id (checkLookHolds) where a phase start is fenced on the generation and
	// the phase. So are the two starts of the retro Legion runs after a close: the start of the
	// retro's agent (RetroRun), its task's or the wake of the agent the idle release released, is
	// fenced on the run's open retro and its agent (retroHolds), and the wake of a gate root's
	// architect for a finding that retro publishes (RetroWake) on the retros the gate root takes
	// the wake of (retroWakeHolds).
	var check *record.ProductionCheck
	// roleRow is the role's phases row, read once for the entry fence below; the design gate's
	// fence of a first phase reads its move from the same row (firstPhaseStart). A start the fence
	// does not read it for keeps the zero row.
	var roleRow record.PhaseRow
	retroStart := payload.RetroRun > 0 || payload.RetroWake
	switch {
	case payload.CheckLook > 0:
		if check, err = r.checkLookHolds(ctx, row, payload, issue); err != nil || check == nil {
			return err
		}
	case payload.RetroRun > 0:
		if holds, err := r.retroHolds(ctx, row, payload, issue, token); err != nil || !holds {
			return err
		}
	case payload.RetroWake:
		if holds, err := r.retroWakeHolds(ctx, row, payload, issue); err != nil || !holds {
			return err
		}
	default:
		// A start of a tree root's architect runs on the tree's generation, which a next change of
		// the root leaves; every other row serves the issue's own (record.Issue.GenerationOf).
		current := issue.GenerationOf(payload.Op, payload.Role)
		if payload.Generation != current {
			r.log.Info("outbox supervise row serves an earlier generation; finished without acting", "row", row.ID, "issue", issue.Key,
				"generation", payload.Generation, "current", current, "op", payload.Op, "role", payload.Role)
			return nil
		}
		// A task's retirement names the phase that was stopped, which the issue has left by
		// design — it waits in awaiting_children, or has come back to that phase on an entry of
		// its own — so it is decided here, after the generation check and before the phase and
		// entry fences below, which would finish it unrun. Its own bounds are the run and the
		// entry it names (retireStoppedTask). It carries no check look (record's validation
		// refuses one on any operation but a start), so it always reaches this branch.
		if payload.Op == "retire_task" {
			return r.retireStoppedTask(ctx, row, payload, issue, token)
		}
		// A start names the phase it was queued for, and one of a phase the issue has left is not
		// its work (record.Issue.HoldsStart, which is record.PhaseHolds with the run left to the
		// fence above). The supervisor asks record.PhaseHolds again under the machine's lock, with
		// the run as well (supervise.StartWork, the machine's own judge below).
		if payload.Phase != "" && !issue.HoldsStart(payload) {
			r.log.Info("outbox start serves a phase the issue has left; finished without acting", "row", row.ID, "issue", issue.Key,
				"phase", payload.Phase, "current", issue.Phase, "role", payload.Role)
			return nil
		}
		// A start carries the phase entry its task is of (record.SuperviseRequest.Entry), and the
		// role's phases row names the entry its phase is on now (record.PhaseRow.Entry). A row
		// below that number carries work a later entry of the same phase has superseded, and that
		// entry's own start carries that entry's task, so running this one would hand the worker
		// work the record has moved past. Finishing it here is what lets a start row be a message
		// with no state of its own: a row that outlives its entry is harmless rather than
		// something to rewrite.
		//
		// Only a row that carries an entry and names a phase is held to it: a production check's
		// look carries neither and is fenced on its check above, every start of no entry
		// (record.SuperviseRequest.Entry, which lists them) is held to the generation alone, and
		// so is a root architect's start, which carries an entry and names no phase, since that
		// architect serves every phase of its tree and its row must act whatever phase the root
		// stands in. What keeps one entry to one task for the architect is the claim's own rule:
		// a delivery of an entry it was already queued a task of queues no second one
		// (supervise.Claim.GivenEntry).
		if payload.Entry > 0 && payload.Phase != "" {
			if roleRow, err = r.phaseRow(ctx, row.Issue, payload.Role); err != nil {
				return err
			}
			if payload.Entry < roleRow.Entry {
				r.log.Info("outbox start serves an entry its role has left; finished without acting", "row", row.ID, "issue", issue.Key,
					"phase", payload.Phase, "entry", payload.Entry, "current", roleRow.Entry, "role", payload.Role)
				return nil
			}
		}
	}
	machine, found := r.supervisor.Machine(token)
	switch payload.Op {
	case "start":
		// A wake's start (WakeKind) brings a released role back, and one a park, a close or a
		// moved phase took over while the row waited — the pause holds a wake's row for as long as
		// it stands — is that path's to start again, not the wake's: the row finishes here, above
		// StartedBy, so it records no start against the claim (decision 10 of dispatch://INFRA-3759).
		// A wake of the retro after a close (retroStart: its agent's, or a gate root's architect
		// for a finding of it) is the one wake of a claim the daemon took over: a stop suspended
		// that claim, and the retro's open record, which fenced the row above, is what says it is
		// wanted back.
		if payload.WakeKind != "" && !retroStart && found {
			if held := machine.Claim(); held.State == supervise.StateSuspended && held.SuspendedBy == supervise.SuspendedByDaemon {
				r.log.Info("outbox wake start of a role the daemon took over; finished without acting", "row", row.ID,
					"issue", issue.Key, "role", payload.Role, "wake", payload.WakeKind, "pause", payload.Pause)
				return nil
			}
		}
		// An issue out of Legion's work — closed, stopped, sent back to triage — has had its
		// Sandbox given back by the leave that took it out, so a start that reaches the runner
		// behind that leave would build the pod again and pick up the claim that leave had just put
		// down. The row returns here, above machine.StartedBy, so it records no start against the
		// claim: the leave's own stop is not superseded by it, and the suspension that follows that
		// stop is not dropped for a start that started nothing. admit.(*Admission).finishFencedStarts
		// deletes an owed start of the same shape on the same predicate, so a row that never reaches
		// a lane and one that does are declined alike.
		//
		// The issue's recorded status, not the last Dispatch status, governs ordinary starts.
		// Production checks and retros after a close can start after the issue leaves work.
		if payload.CheckLook == 0 && !retroStart {
			if !record.InLegionsWork(issue) {
				r.log.Info("outbox start of an issue out of Legion's work; finished without acting", "row", row.ID,
					"issue", issue.Key, "status", issue.Status, "phase", issue.Phase, "role", payload.Role)
				return nil
			}
			// A stopped task isn't a running step. Read its role from the plan, and don't
			// record the start: only a restart of the task itself brings this worker back.
			if record.HeldFor(issue, record.HoldTaskStopped) {
				var stopped claim.Role
				if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					stopped, err = workflow.StoppedStepRole(ctx, r.records, tx, issue)
					return err
				}); err != nil {
					return fmt.Errorf("read the stopped step of %s for outbox row %d: %w", issue.Key, row.ID, err)
				}
				if stopped == payload.Role {
					r.log.Info("outbox start of the role of a stopped task's step; finished without acting", "row", row.ID,
						"issue", issue.Key, "role", payload.Role, "from", issue.Hold.From)
					return nil
				}
			}
		}
		news, finished, err := r.startNewsOf(ctx, row, issue, payload, roleRow, machine, found, token)
		if err != nil || finished {
			return err
		}
		// A start whose claim's slot or step's role the issue's live pod was built before waits on
		// this row, before it creates or hands anything to a claim: a launch into that pod
		// would replace it with the issue's disk, and only the pod's update round or its release may.
		// The slot the claim runs in is read by the record's one rule (record.StartSlot): the slot
		// of the claim's agent (claim.Token.Slot), which need not be its step's role, since the
		// slot of a second agent of one role (`implementer-2`) is a name no role has.
		slot, err := record.StartSlot(payload.Role, token)
		if err != nil {
			return err
		}
		if err := r.roleWaitsForItsPod(ctx, row, issue, slot, payload.Role); err != nil {
			return err
		}
		// So does a step of a task on a branch of its own where a daemon below the contract whose
		// shim adopts a task's branch made the live pod (taskBranchWaitsForItsPod).
		if err := r.taskBranchWaitsForItsPod(issue, payload); err != nil {
			return err
		}
		// A suspension that holds — the operator's or the controller's — holds its
		// claim until a resume lifts it: the start, and the task it gives, wait on the row's
		// backoff. StartedBy refuses the same in the claim's own decision. A check start of a new
		// look does not wait: its look cannot run, and ends, its cause naming the holder
		// (checkLookHeld). The boot's new task of a look that is open already
		// (record.SuperviseRequest.LookReissue, workflow's RepairOpenChecks) waits as a phase start
		// does: it starts no look, so the hold ends none, and a last look's end would close the
		// check as not run (R6 of dispatch://INFRA-3518). The look's own bound still ends the look
		// while the row waits, and the row then finishes at its fence (checkLookHolds). A retro's
		// start waits as a phase start does: should the hold last to the retro's bound, the bound
		// ends the retro, and the row's next try finishes (retroHolds).
		if found {
			if held := machine.Claim(); held.RuleHolds() {
				if payload.CheckLook > 0 && !payload.LookReissue {
					return r.checkLookHeld(ctx, row, payload, *check, held.Holder())
				}
				return fmt.Errorf("start %s of %s: %w", payload.Role, issue.Key, held.RuleHoldError())
			}
		}
		// A task of a next change written before the generation's start at the branch ran
		// starts the working copy at the branch its merge moved before it is sent
		// (record.SuperviseRequest.StartAt, supervise.Delivery.StartAt). The start carries the
		// final head the issue's last pull request merged, which the shim's frame requires
		// (shimwire.StartAtBranch), and that head is found here, before any claim is created or
		// told of the start (startMergedHead): the head the start was written with, else the head
		// the issue's merge snapshot names now, else the merged pull request's head read from
		// GitHub. Where none of them gives one, the role's start waits: the owning architect is
		// told once which head is missing (noStartMergedHead), and the row answers a routine
		// wait (mergedHeadWait), so no claim is created, no role starts and no task is queued.
		// The row runs again on its backoff, and the attempt that finds a head starts the role
		// at the branch with that head.
		carriesTask := payload.Task != "" || payload.Awaiting != nil || payload.News
		var startAt runtime.StartAt
		if at := payload.StartAt; at != nil && carriesTask {
			head, err := r.startMergedHead(ctx, issue, *at)
			if err != nil {
				return err
			}
			if head == "" {
				if err := r.noStartMergedHead(ctx, issue, payload, at.Bookmark); err != nil {
					return err
				}
				return mergedHeadWait(issue, payload, at.Bookmark)
			}
			startAt = runtime.StartAt{Bookmark: at.Bookmark, Base: at.Base, MergedHead: head}
		}
		// The issue's gate root and whether it holds its own design gate are read on the Dispatch
		// chain at each start and written on the claim (supervise.Machine.MarkLaunch), since
		// supervise holds no store: the gate root is what the launch names as its LEGION_TREE and
		// the label of a pod it makes (decision 13 of dispatch://INFRA-4730), and the mark is what
		// the machine reads a gate holder's architect by, for the stop refusal, the exit
		// suspension, the superseding of a task and the root's hearing guard (R18 of
		// dispatch://INFRA-3320). The tree the claim stores is its issue's stored tree, which the
		// claim's admission writes for the release before (store.Store.AdmitClaim) and no decision
		// reads.
		//
		// A start of the retro after a close launches in its issue's own lifecycle, which the
		// issue's cleanup leaves open while its retro is open or the issue takes a retro's wake (the
		// cleanup's wait, cleanupClosedIssue), so it reopens nothing.
		launch, err := r.launchOf(ctx, issue)
		if err != nil {
			return err
		}
		// On a chain the copy cannot show to its top the start reads no gate root (launchOn), and
		// the daemon starts nothing and makes no root there, while work under way goes on (R16 of
		// dispatch://INFRA-3320). So a start that would make a claim, or launch one no start of
		// this release has marked (Claim.LaunchTree "", which LaunchedTree reads as the tree the
		// claim stores), waits on the outbox's backoff, noting its issue for R16's re-read as a
		// notice that waits on its chain does; the re-read holds a noted key once, so a note at
		// each attempt adds no Dispatch read. Once the chain is known, the row starts the claim
		// under its gate root. Any other start goes on, and its claim keeps the gate root and the
		// gate its last launch carried until the chain is known: the running architects' pass
		// relaunches an architect then (supervision.relaunchUnderGateRoots), and a phase worker
		// takes them at its next start.
		if launch.tree == "" {
			var held supervise.Claim
			if found {
				held = machine.Claim()
			}
			if !found || held.LaunchTree == "" && held.RunsNothing() {
				if r.noteUnknownChain != nil {
					r.noteUnknownChain(issue.Key)
				}
				return wait.Errorf("the start of the %s of %s waits for its Dispatch chain to be known: %w", payload.Role, issue.Key, record.ErrChainUnknown)
			}
			r.log.Info("outbox start on an unknown Dispatch chain; its claim keeps the gate root its last launch carried", "row", row.ID,
				"issue", issue.Key, "role", payload.Role, "launch_tree", held.LaunchTree)
		}
		if !found {
			if err := r.provisionWorkspace(ctx, issue); err != nil {
				return err
			}
			machine, _, err = r.supervisor.Create(ctx, supervise.Claim{
				Token: token, Project: r.project, Tree: issue.Tree, LaunchTree: launch.tree, Issue: issue.Key, Role: payload.Role,
				State: supervise.StateQueued, HoldsGate: launch.holdsGate,
			}, "")
			if err != nil {
				return fmt.Errorf("create claim %s: %w", token, err)
			}
		} else if launch.tree != "" {
			if err := machine.MarkLaunch(ctx, launch.tree, launch.holdsGate); err != nil {
				return fmt.Errorf("mark the launch of claim %s: %w", token, err)
			}
			// An architect whose process runs under another gate root, with another answer to
			// whether its issue holds its own gate, or with another answer to whether it is its
			// tree's root architect, is relaunched in its session, at its turn's end, so its plugin
			// registers that gate root, it is told the design gate steps of a gate it holds and its
			// launch reads the owner walk again for its prompt; one with no process launches so by
			// the mark above (supervise.GateRootMoved, R18 and R22 of dispatch://INFRA-3320). A
			// phase worker keeps both until a start finds it with no process.
			if payload.Role == claim.RoleArchitect {
				moved := supervise.GateRootMoved{Claim: token, Tree: launch.tree, HoldsGate: launch.holdsGate, Root: launch.root}
				if err := machine.Handle(ctx, moved); err != nil {
					return fmt.Errorf("relaunch claim %s under its gate root %s: %w", token, launch.tree, err)
				}
			}
		}
		// The task this start gives the claim, nil for a start that carries none. It is built here,
		// before the start is recorded, because the record reads it: a task the claim holds back
		// for a root that had no architect to hear it goes at the start, unless this start's own
		// task takes its place (supervise.Machine.StartedBy), and that is decided against the
		// request delivered below, so the two never read different starts.
		//
		// The row's phase, already held to the issue's above, travels with the delivery: it is
		// what says the task is still the work to do once the delivery has outlived its id. The
		// row's entry travels with it too, the number the start's own transaction raised on the
		// role's phases row (record.PhaseRow.Entry): it is what the completion this task's turn
		// reports is held to (intake.EntryFence), and what says a later row carrying the same
		// entry queues no second task of it (supervise.Claim.GivenEntry). A start that hands
		// the role the work of the entry its row already names travels with the mark that
		// says so (record.SuperviseRequest.ResendEntry), and the claim takes its task though
		// it was given that entry. A check start's look and check instance travel the same way:
		// the claim serves that look once a turn takes the task (supervise.Claim.ServingCheck, which
		// the owed route reads), and the look fence holds the task to it (supervise's lookHolds).
		// The look's id travels with them: the look's task gives it to the worker, and the claim
		// keeps it with the delivery, where the fence reads it
		// (record.SuperviseRequest.LookID, supervise.Delivery.LookID). A retro start's run travels
		// the same way, and says a completion this task's turn reports that names no check is the
		// report of the retro after the close of that run (supervise.Claim.ServingRetro). The row
		// travels as well: the claim writes it with the delivery, so a retry of this row (a
		// settle or a ClaimReady below that failed, a crash before the row finished) queues the
		// task again neither while it is pending nor once the claim has retired it
		// (supervise.Claim.DeliveredRows), and that same record is what says, when the row
		// settles what its task named, that the claim has it (settleKept). What the task names
		// of what its tree is owed travels with it as well (supervise.Delivery.Kept): the
		// claim's write of the delivery takes those rows from this start row and holds them
		// under that claim and delivery id, and the write recording the turn's confirmation
		// tells them (the claim store's putDelivery, 20261101163106_parked_decisions). So does the
		// fact that a reviewer's task ends with the daemon's two sentences of its review round
		// (record.SuperviseRequest.RoundNamed, or the round newsForStart names on a reviewer's start
		// queued for news alone: startNews.roundNamed): the one place each prompt is composed reads
		// it there, and gives a reviewer's task of a row that lacks it, which only a row of the
		// release before this one can be, those sentences naming no commit and no entry
		// (supervise's Delivery.message). A resume task of an answered root carries no text of its
		// own, and the wait it answers instead (supervise.Delivery.Resume): it is queued with the
		// news its start carries as its whole text, empty where it carries none, and at each send
		// its text is written from the record as it stands then (the daemon's rootTask), with that
		// news rendered after it (narrowedNews). The news the task carries travels the
		// same way (supervise.Delivery.News): the task is the start's own text and the news after
		// it, the round's two sentences after the news where the task names them (renderNews), the
		// send renders that news again from the record (the daemon's designNews), and the write
		// recording the turn's confirmation makes what the prompt of that turn carried the
		// delivery's credit, which the write recording the turn's result folds into the told rows
		// (supervise.Delivery.Carried, the claim store's settleDesignNews). A start queued for news
		// alone travels marked so (supervise.RequestDeliver.NewsOnly, stored as
		// pending_task_deliveries.news_only): its task holds no work, so the machine refuses it
		// behind any task that does, the one a running turn works among them, and the row waits on
		// its backoff until that turn has ended. A task of news alone the worker has not taken
		// gives way to a start of an entry, whose own task carries that same news (supervise's
		// Machine.supersedes), so the start that StartedBy is told of below reads it too.
		// A retro wake of the architect of a gate root out of Legion's work
		// (record.SuperviseRequest.RetroWake) names no run and holds no decisions: its delivery
		// passes generation 0 (a task of no run) so supervise's asksRoot does not hold it behind
		// Deps.RootHears while that issue is out of work. Its id is marked as such a wake's
		// (supervise.RetroWakeTaskID), the one record of what it is: the send drops it once its
		// issue takes the wake no more (Deps.RetroWakeHolds).
		// The plan task whose step the start starts travels too (record.SuperviseRequest.PlanTask,
		// supervise.Delivery.PlanTask), stored with the delivery, so the send-time read of the
		// task's text reads its own task by its id (taskText) after a restart as well.
		var task *supervise.RequestDeliver
		if carriesTask {
			kept, err := keptJSON(payload.Kept)
			if err != nil {
				return err
			}
			resume, err := resumeJSON(payload.Awaiting)
			if err != nil {
				return err
			}
			generation, id := payload.Generation, fmt.Sprintf("%s%d", outboxDeliveryPrefix, row.ID)
			if payload.RetroWake {
				generation, id = 0, supervise.RetroWakeTaskID(id)
			}
			task = &supervise.RequestDeliver{Claim: token, Task: news.task, Phase: payload.Phase, Generation: generation,
				Entry: payload.Entry, ResendEntry: payload.ResendEntry, RoundNamed: news.roundNamed,
				CheckLook: supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}, LookID: payload.LookID,
				RetroRun: supervise.RetroRun(payload.RetroRun),
				ID:       id, Row: row.ID, Kept: kept, Resume: resume, News: news.news, NewsOnly: payload.News, PlanTask: payload.PlanTask, Branch: payload.Branch,
				StartAt: startAt}
		}
		// The claim remembers the newest start run against it, so a stop written before this one
		// is finished rather than acted on however late it arrives (see "suspend" below). A claim
		// this row created has no older stop to fence, and recording it here rather than only for
		// a claim that already existed keeps one rule instead of a special case.
		if err := machine.StartedBy(ctx, row.ID, task); err != nil {
			return fmt.Errorf("record the start of claim %s: %w", token, err)
		}
		// A start whose wake carried an Envoy message marks its claim before it asks for the
		// launch, so that launch waits in the pacing's message queue (dispatch://INFRA-5682 R1).
		// The listener's report that raised the wake marked the claim in its own transaction
		// (workflow's listenerWake), and that mark stands unless the role has taken a turn since,
		// so the write here keeps it; it marks a row a daemon before this release queued. The
		// mark is the row's own creation time, which is the moment the wake that wrote it was
		// raised (the outbox's created_at), and not the moment this attempt runs: a row retried
		// or held until after the role has taken a turn would otherwise write a mark later than
		// that turn, which read the message, and the mark would stand, so the claim's next wake,
		// whatever raised it, would take the message queue. Marked at the row's time, such a
		// retry writes a mark that does not stand (the store's MarkClaimMessageTx). The
		// machine is told the mark the store holds, in whatever state the claim is: a start that
		// meets a wake already waiting asks for no launch, and that wake moves by the mark alone.
		switch payload.WakeKind {
		case pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic:
			mark, err := store.MarkClaimMessage(ctx, r.pool, token, row.CreatedAt.UTC())
			if err != nil {
				return err
			}
			if !mark.IsZero() {
				if err := machine.Handle(ctx, supervise.MessageMarked{Claim: token, At: mark}); err != nil {
					return fmt.Errorf("mark claim %s for its waiting message: %w", token, err)
				}
			}
		}
		found := machine.Claim()
		state := found.State
		// A phase worker's start is one row that carries its task, so the claim is brought back
		// and told its work here, in that order, and nothing of the start waits on another row.
		// Whether the row waited for the issue's admission slot before the lane took it is
		// settled by then (workflow.StartOrOwe); by here it is a start like any other.
		//
		// The phase and run this row was queued for travel with the request that brings the claim
		// back (supervise.StartWork): the fences above read the issue in a transaction of their
		// own, which the workflow's move of the issue does not wait on, so the machine judges the
		// same rule again under its own lock before it starts a process, and a start the issue has
		// left since starts none and is finished without acting here (supervise.ErrStartLeft). So
		// does the agent of the start's step (startAgent): the decision that brings the claim back
		// leaves the claim's session behind where it is another agent's, and records this one.
		agent, err := r.startAgent(ctx, issue.Key, token, payload.Agent, found)
		if err != nil {
			return err
		}
		work := supervise.StartWork{Phase: payload.Phase, Generation: payload.Generation, Agent: agent}
		var brought error
		switch state {
		case supervise.StateQueued:
			if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, Start: work}); err != nil {
				brought = fmt.Errorf("start claim %s: %w", token, err)
			}
		case supervise.StateSuspended:
			// The role owns the issue's phase this start is for: the rule resumes it, unless the
			// operator or the controller suspended it meanwhile (supervise's
			// Claim.RuleHolds), when the task's delivery below waits instead. A check start resumes
			// the role the check records the close or a pending look suspended, in a Sandbox the
			// resume relaunches (runtime/sandbox's relaunch), and a retro's start resumes the retro's
			// agent an idle release or a stop suspended, or the gate root's architect its issue's
			// stop did.
			reason := fmt.Sprintf("start row %d of %s (phase %q)", row.ID, issue.Key, payload.Phase)
			switch {
			case payload.CheckLook > 0:
				reason = fmt.Sprintf("start row %d of %s (production check look %d)", row.ID, issue.Key, payload.CheckLook)
			case payload.RetroRun > 0:
				reason = fmt.Sprintf("start row %d of %s (the retro after the close of run %d)", row.ID, issue.Key, payload.RetroRun)
			case payload.RetroWake:
				reason = fmt.Sprintf("start row %d of %s (a finding of a retro after a close it is the gate root of)", row.ID, issue.Key)
			}
			if err := machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: reason, Start: work}); err != nil {
				brought = fmt.Errorf("resume claim %s: %w", token, err)
			}
		case supervise.StateFailed:
			// A boot rule-resume that spent its launch budget is terminal for this row: retrying it
			// with RequestRetry would reset that budget and launch forever. The failure's workflow
			// fact and boot report name it. Other workflow starts retain their existing retry rule.
			if payload.RuleResume {
				r.log.Info("outbox boot rule-resume finished: its claim spent the launch budget", "row", row.ID, "issue", issue.Key, "role", payload.Role)
				return nil
			}
			// A start that asks for a new session has the retry forget the recorded one, inside
			// that one decision: the operator's `legion claims retry --fresh-session`, which is
			// refused by whatever refuses this row rather than having discarded the session first.
			// So does the held phase's retry of a claim held for OpenAI's cyber-policy refusal,
			// asked or not, and every other start of such a claim is refused (startRetry,
			// supervise's freshSession).
			// A production check look's start is the half-open trial of a checking role that
			// failed: it retries the claim with one attempt left of each budget its failure spent,
			// never a fresh budget, so a role that cannot start launches once a look rather than
			// until a whole budget runs out at every look up to the check's bound
			// (supervise.RequestRetry.OneAttemptLeft). A check start never asks for a new session
			// (workflow's startLook); the resets a person or the controller makes, which give the
			// whole budget, are the API's retry and fresh session (supervise.RequestAskedRetry).
			again := startRetry(token, payload, work)
			again.OneAttemptLeft = payload.CheckLook > 0
			if err := machine.Handle(ctx, again); err != nil {
				if !errors.Is(err, supervise.ErrStartLeft) {
					return r.retryRefused(ctx, row, issue, payload, machine, err, "retry claim")
				}
				brought = fmt.Errorf("retry claim %s: %w", token, err)
			}
		case supervise.StateRetired:
			// A retired claim was closed with its issue (an issue closed as done, or one whose
			// retention ended, which also removed its workspace), its agent reported its own exit (a phase
			// worker or a child's own architect, which supervise's exit retires), or an operator
			// stopped it. So the workspace is provisioned, which brings back one the end of a retention removed,
			// before the agent is launched again, resuming the kept session unless it was forgotten
			// or belongs to another agent (supervise's revive). A check start and a retro's start
			// relaunch the role their record names, in the issue's own lifecycle, which the issue's
			// cleanup keeps while the retro holds it (cleanupClosedIssue). A claim the retry is held from
			// (supervise.Claim.RetryHeld) has no agent
			// launched, so nothing is provisioned for it, and the machine's refusal finishes the row.
			retry := startRetry(token, payload, work)
			if !machine.Claim().RetryHeld(retry) {
				if err := r.provisionWorkspace(ctx, issue); err != nil {
					return err
				}
			}
			if err := machine.Handle(ctx, retry); err != nil {
				if !errors.Is(err, supervise.ErrStartLeft) {
					return r.retryRefused(ctx, row, issue, payload, machine, err, "launch again the agent of retired claim")
				}
				brought = fmt.Errorf("relaunch retired claim %s: %w", token, err)
			}
		}
		if errors.Is(brought, supervise.ErrStartLeft) {
			r.log.Info("outbox start serves a phase or a run the issue left before its claim was brought back; finished without acting", "row", row.ID,
				"issue", issue.Key, "phase", payload.Phase, "role", payload.Role, "error", brought)
			return nil
		}
		if brought != nil {
			return brought
		}
		// A claim that, once brought back above, still holds a task of this row's phase and run that
		// it will work is given that task: one not yet confirmed (a claim whose process is gone keeps
		// the task it held, and a death in a turn takes the task back unconfirmed, behind the sentence
		// saying so), or one confirmed in the turn the claim is working. The row's own task would
		// follow it as a second prompt for work already under way, so it is not delivered when it is
		// the phase's resume task (promotion's) or this row retried a claim that was running nothing —
		// one that failed, as the architect's retry of the held phase relaunches it, or one an
		// operator stopped, as the operator's retry of its phase relaunches it — since the retry sends
		// the kept task itself. A confirmed task on a claim not working is over: the decision above
		// retired it here, or retires it first when a launch whose outcome was uncertain is released
		// and spawned again, after this start, so the row's task goes in its place. A check start
		// and a retro's start name no phase, so neither is ever one of these: each look's task, and
		// the retro's, is delivered, its row id its delivery's, and a delivery with no phase is held
		// by nothing (supervise's phaseHolds), so the task reaches the role the record names
		// whatever the issue's phase.
		held, gave := machine.Claim(), false
		if (payload.ResumeTask || supervise.FailedOrRetired(state)) && keepsStartTask(held, payload) {
			r.log.Info("outbox start of a claim that holds its phase's task; not delivered again", "row", row.ID, "issue", issue.Key,
				"role", payload.Role, "phase", payload.Phase, "held", held.Pending.ID)
			// Which entry the claim is recorded as given here is the entry of the task it is
			// holding, never the entry this row carried, and the two differ.
			//
			// A start of the entry whose work the claim holds records that entry
			// (supervise.Machine.EntryGiven): the claim was given that work, so the difference
			// between the entry the role's phases row names and the entry its claim was given
			// closes without a second task reaching the worker. Where the delivery that queued
			// that task recorded the entry already — supervise's queue writes Claim.GivenEntry in
			// the transaction that writes the delivery — EntryGiven leaves the number where it
			// stands, since it only rises.
			//
			// A start of a later entry, whose task the claim is still working, records nothing.
			// That claim was given the earlier entry's work and no other, and recording this row's
			// entry on it is the defect the entry exists to close, rebuilt here: the claim would
			// read level with its phases row, workflow.OwedEntry would answer false, nothing would
			// send the row's own task, and every completion of the task the worker actually holds
			// would be refused as behind. Recording nothing leaves no worker with nothing to do.
			// Which turn that leaves depends on the state this branch was reached in. A working
			// claim finishes the turn it is in; its completion of the earlier entry is refused
			// 409 with nothing recorded, which is right, since the phase was entered again. A
			// failed claim is in no turn at all: the state switch above relaunched it
			// (supervise.RequestRetry), and the relaunch hands it the earlier entry's task,
			// which it still holds unconfirmed (supervise's sendPending), so its first
			// completion is the one refused instead. Either way the admission pass sends the
			// row's own entry's task on the first pass after that task is retired, since it
			// passes over a claim whose pending delivery is still worked (admit's
			// resumeSlottedWorkers, workflow's SendOwedEntry).
			//
			// The gave flag below stays false either way, since what it answers is whether the
			// task was handed over (settleKept), not whether the entry was recorded.
			if payload.Entry > 0 && held.Pending.Entry == payload.Entry {
				if err := machine.EntryGiven(ctx, payload.Entry); err != nil {
					return fmt.Errorf("record entry %d as given to claim %s: %w", payload.Entry, token, err)
				}
			}
		} else if task != nil {
			if r.beforeStartTask != nil {
				r.beforeStartTask(ctx, row, payload)
			}
			if err := machine.Handle(ctx, *task); err != nil {
				return fmt.Errorf("deliver to claim %s: %w", token, err)
			}
			gave = true
		}
		// A start that finds an architect running is a return of its issue while its session
		// lived on: the issue's return to Legion's work, or, for a child's own, a start of the child's
		// mid-phase work (admit's promotion) or the child's next first phase start (a
		// rerun, or a person's move back to todo). A stop suspends every claim of its issue, and a
		// child's leave suspends or closes the child's
		// architect. After either, this happens only when the claim was mid-launch when the
		// suspend ran (the machine ignores a suspend while launching), or the start ran before
		// it. A running child that a person sets back to todo goes through no leave, so its
		// start finds the architect running unless something else stopped it. No ready follows,
		// and a ready is what tells the architect the issues it owns (workflow's claimReady),
		// so the start applies that fact itself, for the running launch, once per start row,
		// on the start's own issue: the architect is told its issues at their new generation, a
		// root's whole tree and a child's own subtree, each through the workflow's one composer
		// (workflow.QueueCatchUp). Its catch-up names what nobody claims, which this row's task
		// may name too, so the decisions the task carries are settled first (settleKept) and the
		// catch-up is composed without them; the settle after the row then finds nothing left to
		// do. A retry of the row queues the task no second time and applies the fact once.
		//
		// That catch-up stands in place of a launch, so it is a wake of the architect and takes a
		// turn in the daemon's pacing like the launch it replaces: the fact says so (Paced), the
		// engine takes the turn inside the fact's transaction and writes the row due at it
		// (workflow's claimReady), and this runner writes the line that wake writes when the row
		// runs (wakeRan). A start that launches instead took its turn at the machine's gate above
		// (supervise's reserveWake), so one start row is one wake either way. This holds for every
		// architect, a root's or a child's own. A start queued for news alone
		// (record.SuperviseRequest.News) is no re-admission of either, and tells the architect its
		// news and nothing else; nor is the wake of a closed tree's root architect for a finding of
		// a retro after a close (RetroWake), whose tree runs no work to catch up on and whose task
		// says what woke it.
		if !payload.News && !payload.RetroWake && supervise.SaidReady(state) && payload.Role == claim.RoleArchitect {
			if err := r.settleKept(ctx, row, payload, gave); err != nil {
				return err
			}
			if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("start-running:%s:%d", token, row.ID),
				intake.ClaimReady{Issue: issue.Key, Role: payload.Role, Launch: machine.Claim().Generation, Paced: true}, r.handlers...); err != nil {
				return fmt.Errorf("tell the running architect of %s its issues: %w", issue.Key, err)
			}
		}
		return nil
	case "suspend", "step_stop":
		// A step stop is a suspend of the process of the step a stopped task ran (workflow's
		// stopTask): the same fence, the same source (the daemon), so the session stays, the
		// step's pending task retires with it (supervise's RetiresPhaseTask), the stranded report
		// passes over it and an idle release cannot take it over. It is an op of its own only so
		// the open-issue invariant can tell it from the stop of an issue the workflow takes out.
		if !found {
			return r.stopWithoutMachine(ctx, row, token)
		}
		held, stoppable := claimToStop(machine)
		if !stoppable {
			// The claim runs nothing, so there is nothing to suspend.
			return nil
		}
		// Whether the suspend still acts is workflow.StopActs's rule, which promotion reads too,
		// with the fence its issue stands at and the pod its claim runs in (stopActs), on the claim
		// claimToStop answered. Its LastStartRow is the newest start's even where that is the
		// published view: the start rows that write it (supervise.Machine.StartedBy) run on this
		// row's lane one row at a time, so none is in flight while this row runs. A left pod's
		// close's suspend is also held by the turn fence below.
		if acts, err := r.stopActs(ctx, row, payload, held); err != nil || !acts {
			return err
		}
		// The suspend of a left pod's close is fenced on the turn start its workspace check read
		// (record.SuperviseRequest.TurnStart): a turn of the claim that started after it may have
		// made work the check's read did not see, so the stop finishes without acting, as a
		// release's role stop is cancelled by a turn after its mark. The claim stays live in its
		// pod, the close's Sandbox suspension carries the same fence and finishes without acting
		// (store.IssueSuspension), so nothing of the close outlives the hold, and the next idle
		// pass decides the close again with a read of its own (workflow.LeftPodClose).
		//
		// The two compare on one precision. The fence is claims.last_turn_start, which the
		// database keeps to the microsecond, and the machine's stamp of the same turn carries the
		// nanoseconds of the clock that made it (supervise.Claim.LastTurnStart), so the stamp is
		// read to the microsecond too: the turn the check saw then reads equal to the fence, not
		// after it, and only a later turn holds the stop.
		if fence, turned := payload.TurnStart, machine.Claim().LastTurnStart.Truncate(time.Microsecond); fence != nil && turned.After(*fence) {
			r.log.Info("outbox suspend of a left pod's close held: the claim started a turn after the close's check; finished without acting",
				"row", row.ID, "issue", issue.Key, "role", payload.Role, "turn-start", turned, "check-turn-start", *fence)
			return nil
		}
		if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, Reason: payload.Reason, By: supervise.SuspendedByDaemon}); err != nil {
			return fmt.Errorf("suspend claim %s: %w", token, err)
		}
		// A stop and the stop of a stopped task's step suspend a claim through this one body, as a
		// close retires one through issue_close, and each takes a released claim over: the machine
		// re-stamps the suspension's source and this drops the backstop the release left that role,
		// so no later backstop acts on a claim this suspension now owns. Another role's backstop
		// stays (decision 17 of dispatch://INFRA-3759): a worker waiting on a deploy has nothing
		// else to bring it back. The decline of an idle release stays: the issue comes back.
		r.takeOverRelease(ctx, row.Issue, payload.Role)
		return nil
	case "release":
		// One role stop of an idle pod's release. Its fence is the release's own mark and nothing
		// else (store.IssueReleaseStop), where a suspend reads workflow.StopActs: a start that
		// overtook this stop, and at the boundary a delivery the pod must answer, cancel the
		// whole release rather than skipping one role of it, and a stop of a release that is
		// over does nothing at all.
		//
		// That fence is read before anything about the claim, because the boundary's read is the
		// release's and not the claim's: the first role stop of a release is the one row that
		// answers a delivery queued around the mark, and a boundary whose own claim has failed,
		// retired or lost its machine would otherwise return with that delivery unanswered,
		// leaving the release to run on and the pod to be taken for a wake to bring back.
		decision, err := r.trees.IssueReleaseStop(ctx, r.project, row.Issue, row.ID)
		if err != nil {
			return err
		}
		switch decision.Act {
		case store.ReleaseOver:
			r.log.Info("outbox release finished without acting: the pod's release is over",
				"row", row.ID, "issue", issue.Key, "role", payload.Role)
			return nil
		case store.ReleaseCancel:
			hold, why := releaseHold(decision.Cause)
			return r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why)
		}
		// A role stop of an earlier run or phase entry than the issue stands at now is a release
		// the pod was given work after (R20 of dispatch://INFRA-3320): the release is cancelled as
		// any release a start overtook is, rather than this one role being skipped.
		if late, err := r.outlived(ctx, row, payload); err != nil {
			return err
		} else if late {
			return r.cancelOvertakenRelease(ctx, row, payload.Tree, releaseEntryOvertaken)
		}
		if !found {
			return r.stopWithoutMachine(ctx, row, token)
		}
		if _, stoppable := claimToStop(machine); !stoppable {
			// The claim runs nothing, so there is nothing to release.
			return nil
		}
		if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, Reason: payload.Reason, By: supervise.SuspendedByReleased}); err != nil {
			return fmt.Errorf("release claim %s: %w", token, err)
		}
		// The claim is suspended as `released`, so the release's mark records it: it is that set
		// the cancel resumes, the teardown records as the release's roles, and a later row reads
		// to tell a claim this release suspended that something resumed since from one still in
		// the pod (store.ReleaseSuspendedClaim). The row returns its error rather than swallowing
		// it, so a retry suspends and records together.
		return r.trees.ReleaseSuspendedClaim(ctx, r.project, row.Issue, payload.Role, row.ID)
	case "issue_close":
		// An issue's close as done: the claim is retired with its session kept, since the issue
		// is finished and its next run, should a person set it todo again, can resume that session
		// on a pod and a disk of its own (supervise.RequestIssueClose). It is fenced as a suspend
		// is: a newer start means a person set the issue todo again, whose run the close must not end.
		if !found {
			return r.stopWithoutMachine(ctx, row, token)
		}
		if acts, err := r.stopActs(ctx, row, payload, machine.View().Claim); err != nil || !acts {
			return err
		}
		if err := machine.Handle(ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
			return fmt.Errorf("close the issue of claim %s: %w", token, err)
		}
		// The issue is done, so no idle release of its pod is coming: the decline of one goes
		// with the backstop.
		r.forgetIdleRelease(ctx, row.Issue)
		return nil
	default:
		return fmt.Errorf("outbox row %d has unknown supervise operation %q", row.ID, payload.Op)
	}
}

// stopActs is whether payload, a suspend or an issue close the outbox runs as row, still acts on
// held, the claim it stops: workflow.StopActs's rule over the row ids, weighed with the fence its
// issue stands at now (a stop of an earlier run or phase entry, or one queued before a return of
// its issue, stops nothing of a later one), and
// the pod held runs in, which must be the pod the stop was queued for where both name one
// (record.OutlivesPod). It logs why a stop does not act.
func (r *outbox) stopActs(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, held supervise.Claim) (bool, error) {
	fence, err := r.fenceOf(ctx, row.Issue, false)
	if err != nil {
		return false, err
	}
	if !workflow.StopActs(row.ID, payload, held.LastStartRow, &fence) {
		r.log.Info("outbox stop superseded by a newer start, or of an earlier run or phase entry; finished without acting",
			"row", row.ID, "op", payload.Op, "issue", row.Issue, "role", payload.Role, "start-row", held.LastStartRow,
			"generation", payload.Generation, "entry", payload.Entry, "returns", payload.Returns,
			"current_generation", fence.Generation, "current_entry", fence.Entry, "current_returns", fence.Returns)
		return false, nil
	}
	if pod := podOf(held.Locator); record.OutlivesPod(payload.PodUID, pod) {
		r.log.Info("outbox stop of a pod its claim no longer runs in; finished without acting",
			"row", row.ID, "op", payload.Op, "issue", row.Issue, "role", payload.Role, "pod", payload.PodUID, "current_pod", pod)
		return false, nil
	}
	return true, nil
}

// claimToStop is machine's claim as a row that stops it reads it before the stop, and whether the
// claim has anything to stop: a claim its last decision left failed or retired
// (supervise.FailedOrRetired) has let its process go and has no launch under way. It reads the
// published view (supervise.Machine.View), which never waits, and where the view reads the claim
// failed or retired it reads the claim once more through supervise.Machine.Claim before it gives
// up. Giving up decides whether to stop the claim at all, which is "a check a decision must not
// race" (supervise.Machine.Claim): the view reads a failed claim failed until a retry's launch is
// first written (supervise's writeTry), so a row that gave up on the view while a retry's decision
// was in flight would leave that retry to launch the claim the row was to stop. The second read
// waits out the whole decision, the retry's start in the runtime included, which under a Sandbox
// can take minutes; a claim the view reads live is never read that way. The caller's stop decides
// on the claim answered.
func claimToStop(machine *supervise.Machine) (supervise.Claim, bool) {
	held := machine.View().Claim
	if supervise.FailedOrRetired(held.State) {
		held = machine.Claim()
	}
	return held, !supervise.FailedOrRetired(held.State)
}

// keepsStartTask says whether held still holds a task of this start's phase and run that it will
// work: one not yet confirmed — a failed claim keeps the task it held, and a death in a turn takes
// the task back unconfirmed — or one confirmed in the turn the claim is working
// (supervise.Delivery.StillWorked). A confirmed task on a claim not working is over: the claim's
// next decision retires it. A start naming no phase holds none, which is what a production check's
// look is: each look's task is delivered whatever the claim holds. Nor is a task of news alone
// (supervise.Delivery.NewsOnly) the phase's task: a retry of a failed claim that holds only that is
// given its own task, which takes the news task's place where the retry carries an entry, and so
// the news with it (supervise's Machine.supersedes), and otherwise waits behind the news task until
// a turn has taken it.
func keepsStartTask(held supervise.Claim, payload record.SuperviseRequest) bool {
	pending := held.Pending
	return pending != nil && payload.Phase != "" && pending.StillWorked(payload.Generation, payload.Phase, held.State)
}

// startAgent is the agent a start of the claim token of issue is a run of, the one value of it the
// start hands the decision that brings the claim back (supervise.StartWork.Agent): the agent the
// start names (record.SuperviseRequest.Agent), and, where it names none, the agent the steps give
// the claim's name for a claim that records none (supervise.Claim.SessionAgent) and has run nothing
// (supervise.Claim.Launched) (store.ClaimAgentFromSteps), the rule the migration that added the
// record filled every claim of the release before by; every other start that names none hands
// none. held is the claim as the start finds it, made by this try or an earlier one. The steps are
// asked whichever try of the start made the claim: a try that made it and failed before it was
// brought back leaves it so, and the retry finds it made, recording no agent. A claim that has run
// a process holds a session whose agent the steps do not show, so this hands none for it and the
// claim keeps recording none. The row itself is not written, so it reads as that release wrote it.
func (r *outbox) startAgent(ctx context.Context, issue string, token claim.Token, named stepplan.AgentID, held supervise.Claim) (stepplan.AgentID, error) {
	if named != "" || held.SessionAgent != "" || held.Launched() {
		return named, nil
	}
	return store.ClaimAgentFromSteps(ctx, r.pool, issue, token)
}

// stopWithoutMachine is a stop row — a suspend or an issue close — that finds no machine for its
// claim. Creation persists a claim before publishing its machine in memory, and the stop must not
// be consumed in that interval: while the stored claim may still hold a process, the row waits for
// the machine the later publish brings; a claim that runs nothing, or none at all, leaves it
// nothing to stop.
func (r *outbox) stopWithoutMachine(ctx context.Context, row record.OutboxRow, token claim.Token) error {
	pending, err := r.trees.StoredClaimMayRun(ctx, token, row.ID)
	if err != nil {
		return err
	}
	if pending {
		return wait.Errorf("stop claim %s: waiting for its stored claim's supervising machine", token)
	}
	return nil
}

// suspendIssue is the issue_suspend executor, the durable effect of a close, a stop or a
// production check's look: the runtime suspends the issue's Sandbox under its pod lock once the
// store authorizes the close (store.IssueSuspension), waits its pod out and deletes it
// (runtime.IssueSuspender). A pod the runtime deleted, or found gone, once the store authorized
// it, ends the pause's hold of that pod (podDeleted); a pod whose close neither its fence nor the
// store refused ends (endPods). A runtime that runs no pod of an issue (tmux) has none to delete,
// and the close is the end of the issue's run there, so a close its fence does not refuse ends
// what a pod's end ends (endPods): each issue's own close is where its run ends, since no close
// ends a tree's. A close of an issue Dispatch shows done then cleans up the issue's own lifecycle
// (cleanupClosedIssue), under either runtime whatever its fence says, since a reservation an
// earlier try of the row made is the row's to finish.
//
// The row is fenced by its issue's own run, phase entry and pod (record.IssueSuspend), read under
// that same lock (podStands), and the runtime holds it to the pod it was queued for as well
// (runtime.IssueSuspender): a row of an earlier run or entry deletes no pod a return made, and one
// queued for a pod the issue's claims no longer run in deletes nothing (R17 of
// dispatch://INFRA-3320: a cleanup deletes only its own issue's pod). The tree the row carries is
// the release before's, and read here by nothing.
func (r *outbox) suspendIssue(ctx context.Context, row record.OutboxRow, value record.IssueSuspend) error {
	if r.supervisor == nil {
		return errors.New("issue suspension executor has no claim supervisor")
	}
	suspender, ok := r.supervisor.deps.Runtime.(runtime.IssueSuspender)
	if !ok {
		stands, err := r.podStands(ctx, row, value)
		if err != nil {
			return err
		}
		if stands {
			r.endPods(ctx, row.Issue)
		}
		return r.cleanupClosedIssue(ctx, row, value)
	}
	closing := store.IssueClose{Issue: row.Issue, Generation: value.Generation, Row: row.ID, TurnStart: value.TurnStart}
	// ended and authorized are the store's answer under the runtime's pod lock, read by two
	// rules. A close the fence (podStands) or the store refused finishes without acting and may
	// leave the pod standing, so it turns both false. The pause's hold of the pod is the store's
	// own record, so it ends only on a close the store authorized: authorized starts false. The end
	// of the pod also follows a runtime that stops the pod without asking the store, its nil return
	// being the stop: ended starts true.
	ended, authorized := true, false
	if err := suspender.SuspendIssue(ctx, row.Issue, value.PodUID, func(ctx context.Context) (bool, error) {
		if stands, err := r.podStands(ctx, row, value); err != nil || !stands {
			ended = false
			return false, err
		}
		// A close that a launcher's clean read let through takes the pod that read found clean or
		// nothing (record.IssueSuspend.ReadPodUID), read under the pod lock: a pod that took its
		// place is one no read showed clean, so the suspension finishes without acting, and the
		// next pass decides that pod.
		if value.ReadPodUID != "" && !r.holdsPod(row.Issue, value.ReadPodUID) {
			r.log.Info("outbox: the pod the close's launcher read is no longer the issue's pod; the suspension takes nothing",
				"issue", row.Issue, "readPod", value.ReadPodUID)
			ended = false
			return false, nil
		}
		act, err := r.trees.IssueSuspension(ctx, r.project, closing, record.OutOfWorkflow)
		ended = act
		authorized = act && err == nil
		return act, err
	}); err != nil {
		return err
	}
	if authorized {
		if err := r.podDeleted(ctx, row.Issue, "the issue's close, stop or production check deleted its pod"); err != nil {
			return err
		}
	}
	if ended {
		r.endPods(ctx, row.Issue)
	}
	return r.cleanupClosedIssue(ctx, row, value)
}

// cleanupClosedIssue ends the issue's own lifecycle once its close is done: an issue Dispatch shows
// done reserves its cleanup (store.Store.ReserveIssueCleanup) and, once every claim of it has
// retired — its close's issue_close rows run ahead of this one on the issue's lane — has the
// runtime delete what it still holds of the issue by the issue's own identity
// (runtime.Runtime.CleanupIssue) and confirms the cleanup (store.Store.CleanupReservedIssue), so
// the orphan sweep reads the issue's resources as nobody's and a later run opens a lifecycle of
// its own. A claim that has not retired yet makes it a wait, and the row runs again on its
// backoff. An issue a stop took out of work keeps its lifecycle: its claims stay suspended and
// come back with it (R20 of dispatch://INFRA-3320), so a fresh reservation is made for a closed
// issue alone, at the run the row is of, and only while no production check of it is open, whose
// look still starts a role. A reservation an earlier try of the row made is finished whatever the
// issue has done since, which is the store's own rule. Nothing of another issue is reserved or
// deleted. The confirmation is applied as a fact (cleanedUp), which an admission pass waiting for
// that cleanup reads at once.
//
// A retro after a close holds the closed issue's lifecycle too (retroHold): its own retro after
// its close, whose agent works in the pod and whose end queues this suspension again, and the
// wake of a retro's finding the issue takes as a gate root, which may bring its architect back in
// that lifecycle. While either stands the cleanup waits, until the moment it can end at the
// latest, and is reserved once it has ended.
//
// Once the cleanup is reserved, which refuses every later launch of a claim of the issue
// (store.Store.CheckLaunch), each claim of the closed issue that runs nothing — suspended or
// failed — is retired with its session kept (retireStoppedClaims), as its close retired the
// others: a claim run after the close, which a retro's wake or an operator's resume brought back
// and the close of a pod left by the idle rule (workflow.LeftPodClose) or its own failure then
// stopped, would otherwise never retire, and the cleanup, which waits for every claim to retire,
// would wait for good. A claim that still runs is waited on, and the row runs again on its backoff
// until a stop has ended it.
func (r *outbox) cleanupClosedIssue(ctx context.Context, row record.OutboxRow, value record.IssueSuspend) error {
	if r.pool == nil {
		return nil
	}
	var holdUntil time.Time
	lifecycle, reserved, err := r.trees.ReserveIssueCleanup(ctx, r.project, row.Issue, value.Generation,
		func(ctx context.Context, tx pgx.Tx, status string) (bool, error) {
			issue, err := r.records.Issue(ctx, tx, row.Issue)
			if err != nil || issue == nil {
				return true, err
			}
			until, held, err := r.retroHold(ctx, tx, *issue)
			if err != nil {
				return false, err
			}
			if held {
				holdUntil = until
				return true, nil
			}
			if status != record.DoneStatus {
				return true, nil
			}
			check, err := r.records.ProductionCheck(ctx, tx, row.Issue)
			return check != nil && check.Open(), err
		})
	if err != nil {
		return fmt.Errorf("reserve the cleanup of closed issue %s: %w", row.Issue, err)
	}
	if !holdUntil.IsZero() {
		return wait.Until(holdUntil, fmt.Sprintf("the cleanup of closed issue %s waits while a retro after a close holds it, until %s",
			row.Issue, holdUntil.UTC().Format(time.RFC3339)))
	}
	if !reserved {
		return nil
	}
	if err := r.retireStoppedClaims(ctx, row.Issue, "the cleanup of its closed issue"); err != nil {
		return err
	}
	if err := r.trees.CleanupReservedIssue(ctx, r.project, row.Issue, lifecycle.Epoch, r.supervisor.deps.Runtime); err != nil {
		return err
	}
	r.cleanedUp(ctx, row.Issue, lifecycle.Epoch)
	return nil
}

// retireStoppedClaims retires each claim of issue that runs nothing, suspended or failed, with its
// session kept (supervise.RequestIssueClose), as a close retires a claim; why names the act in the
// error of a retirement the machine refuses. A claim this daemon supervises no machine of, and one
// that runs or has retired, is left as it is. Its callers are the two ends of a closed issue's
// claims: the cleanup of the issue's own lifecycle (cleanupClosedIssue) and the end of a retention
// the release before's linger left (retentionEnd).
func (r *outbox) retireStoppedClaims(ctx context.Context, issue, why string) error {
	for _, role := range claim.Roles {
		token, err := claim.NewToken(r.project, issue, role)
		if err != nil {
			return fmt.Errorf("derive the %s claim of %s: %w", role, issue, err)
		}
		machine, found := r.supervisor.Machine(token)
		if !found || machine.Claim().State != supervise.StateSuspended && machine.Claim().State != supervise.StateFailed {
			continue
		}
		if err := machine.Handle(ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
			return fmt.Errorf("retire claim %s at %s: %w", token, why, err)
		}
	}
	return nil
}

// retroHold is whether a retro after a close holds issue's own lifecycle now, and until when, for
// an issue out of Legion's work, whose lifecycle a cleanup or a retention's end would end: a retro
// after the issue's own close is open, until its bound, the latest it ends (its end queues the
// issue's suspension again, the workflow's stopIssueAfterRetro), or the issue takes the wake of a
// retro's finding as a gate root on the Dispatch chain (workflow.TakesRetroWake), until that
// wake's hour has passed. The moment is never earlier than a minute from now, so a hold whose bound
// has come and whose bound row has not run yet is read again a minute on. An issue in Legion's
// work is held by its work, and is answered false.
func (r *outbox) retroHold(ctx context.Context, tx pgx.Tx, issue record.Issue) (time.Time, bool, error) {
	if record.InLegionsWork(issue) {
		return time.Time{}, false, nil
	}
	var until time.Time
	var held bool
	open, err := r.records.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the open retro of %s: %w", issue.Key, err)
	}
	if open != nil && open.BoundAt != nil {
		until, held = *open.BoundAt, true
	}
	now := r.now()
	takes, wake, err := workflow.TakesRetroWake(ctx, r.records, tx, issue, now)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read whether a retro wake holds %s: %w", issue.Key, err)
	}
	if takes {
		held = true
		if wake.After(until) {
			until = wake
		}
	}
	if soonest := now.Add(time.Minute); held && until.Before(soonest) {
		until = soonest
	}
	return until, held, nil
}

// cleanedUp applies the confirmation of issue's cleanup at epoch (intake.IssueCleanedUp), once
// per epoch, so an admission pass that waited for that cleanup runs now rather than at the next
// fact. The cleanup is confirmed whatever the fact does, so a failure is logged and is not the
// row's: the next fact or tick looks again.
func (r *outbox) cleanedUp(ctx context.Context, issue string, epoch uint64) {
	fact := intake.IssueCleanedUp{Issue: issue, Epoch: epoch}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fact.EventID(), fact, r.handlers...); err != nil {
		r.log.Warn("outbox: apply the confirmation of an issue's cleanup failed", "issue", issue, "epoch", epoch, "error", err)
	}
}

// endPods runs the end of issues' pods (podEnded), where attach set it.
func (r *outbox) endPods(ctx context.Context, issues ...string) {
	if r.podEnded != nil {
		r.podEnded(ctx, issues)
	}
}

// podStands says whether payload, row's effect on its issue's pod (a suspension, a workspace check
// or a release), still acts on the pod its issue stands at now: it is not late at the fence its
// issue stands at (record.LateAt: of the run, the phase entry and the count of returns the issue
// stands at, record.Fence), and the pod it was queued for is the one the issue's Sandbox holds
// now, where both name one (record.OutlivesPod). That pod is the runtime's own answer where it
// gives one (runtime.IssuePodReader), the pod a deletion would take, and
// otherwise the one the issue's claims record (record.Store.IssuePodUID). An outbox with no store
// reads no fence, as outlived says. It logs why it does not act.
func (r *outbox) podStands(ctx context.Context, row record.OutboxRow, payload record.OutboxPayload) (bool, error) {
	if r.pool == nil {
		return true, nil
	}
	queued, _ := record.FenceOf(payload)
	now, err := r.fenceOf(ctx, row.Issue, true)
	if err != nil {
		return false, err
	}
	if r.supervisor != nil {
		if reader, ok := r.supervisor.deps.Runtime.(runtime.IssuePodReader); ok {
			if pod, read := reader.IssuePod(row.Issue); read {
				now.PodUID = pod
			}
		}
	}
	switch {
	case record.LateAt(now, payload):
		r.log.Info("outbox pod effect of an earlier run or phase entry of its issue; acts on no pod", "row", row.ID,
			"kind", row.Kind, "issue", row.Issue, "generation", queued.Generation, "entry", queued.Entry, "returns", queued.Returns,
			"current_generation", now.Generation, "current_entry", now.Entry, "current_returns", now.Returns)
		return false, nil
	case record.OutlivesPod(queued.PodUID, now.PodUID):
		r.log.Info("outbox pod effect of a pod its issue no longer runs; acts on no pod", "row", row.ID,
			"kind", row.Kind, "issue", row.Issue, "pod", queued.PodUID, "current_pod", now.PodUID)
		return false, nil
	}
	return true, nil
}

// podDeleted ends the hold a project's pause has on issue's pod once a row has deleted that pod
// (decision 13 of dispatch://INFRA-3759): the issue's suspension (suspendIssue) and a release's
// teardown (releaseIssue). The tree's cleanup ends the holds of its pods in its own transaction
// (store.CleanupReservedIssue). The end takes the issue's lock (store.EndPausePodHoldTx), as every
// writer of a pod hold does. A failed end fails the row, whose retry deletes nothing more, since
// the pod is gone, and ends the hold.
func (r *outbox) podDeleted(ctx context.Context, issue, why string) error {
	ended, err := r.trees.EndPausePodHold(ctx, r.dispatchProject, issue, store.PausePodHoldDeleted, r.now().UTC())
	if err != nil {
		return err
	}
	if ended {
		r.log.Info("pause: a pod's hold ended; the pod was deleted", "issue", issue, "reason", why)
	}
	return nil
}

// releaseIssue is the last act of an idle pod's release, run once the workspace check has found
// nothing in the workspace that origin does not hold (checkIssueWorkspace) and every role stop of
// the release has suspended its claim: it asks the runtime's release (runtime.IssueReleaser),
// which suspends the issue's Sandbox and waits its pod out. The issue stays in the workflow, so the
// runtime keeps a Sandbox that owns the issue's kept volume, Suspended, with that volume, for the
// issue's next pod, and deletes the Secrets that the next launch writes again. It deletes every
// other Sandbox with the role Secrets it owns, and nothing of such a pod's disk survives that.
// That is why the check runs first and the teardown waits for it (store.IssueRelease).
//
// It is the last act of the other release rule too: the release of a pod no role can use
// (workflow.UnownedPodRelease), whose every claim is already failed, retired or suspended. No role
// stop runs before it there, since no role is running; where the release deletes the disk, the
// check before it is the pod's launcher's read (checkIssueWorkspace, record.IssueWorkspaceCheck's
// Launcher), and this teardown runs only once that read found nothing that origin does not hold.
// Its teardown is told from an idle one by the kind its mark carries
// (store.ReleaseDecision.SuspendsNoRole). Such a release
// records no roles, arms no backstop, and logs a line of its own
// naming the Sandbox it released and the state every claim of the issue stood in; each of those
// is explained where it is done.
//
// A release the store no longer authorizes — one whose issue has left the workflow since, or one
// whose pod has been given work again — is cancelled: the pod stays and the claims the release
// suspended are resumed. The authorization the
// teardown acts on is the one the runtime took under its pod lock, not the one this row read
// before it: a notice or a hook prompt runs on a lane of its own, and the wake it makes
// can resume a role between the two reads. So the inner answer is what is carried out — a
// cancel there cancels, and a release that is over by then does nothing — and a pod that still
// stands is never recorded as released, nor given a backstop, nor stripped of its backstops.
//
// A teardown of a release that is over acts on nothing and undoes nothing: a role stop that
// cancelled this release has already resumed what it suspended, and a release that finished
// left the pod gone.
//
// The teardown is one-way from the runtime's read of the store under its pod lock, just before
// the runtime takes the pod: that read commits the release where it acts
// (store.Store.CommitIssueRelease). The runtime reads the issue's Sandbox under that lock first,
// and it asks the store only for a Sandbox of the issue and tree, or for one already gone. It
// refuses a Sandbox labelled for another project, issue or tree before it asks, so that refusal
// commits nothing: the row runs again, and a later takeover or queued start can still cancel the
// release. A step of the runtime after the commit can fail once the pod is gone, and the row then
// runs again. That attempt reads the mark as committed (store.ReleaseDecision.Committed): it
// cancels nothing, and it asks the runtime again, whose steps are each done at most once (a
// Sandbox already gone is done, a Suspended one is not patched again, a Secret already gone
// counts as deleted). Once the runtime has answered, the release's record is the first step, and
// it names the release's mark (store.Store.RecordPodRelease). A record that cannot be written is
// the teardown's error: the mark stands, and the row runs again on the outbox's backoff, until
// workflow.WakeHeldForRelease after the mark (store.ReleaseDecision.MarkedAt), R3's bound. The
// attempt at or past that bound gives up on the record (recordGivenUp) and finishes the steps that
// are left. Its last write, in place of the clear of the mark, settles the wakes taken under the
// mark in place of the record, writes no pod release and clears the mark, in one transaction
// (settleGivenUp, store.Store.SettleUnrecordedRelease), so no wake is taken between the settle and
// the clear. Once that transaction commits, it logs one ERROR line naming the issue, the release
// and the write's error, and the row finishes. A later step that fails runs the row again too.
// Where the record was written, that attempt reads the mark as a release that took its pod
// (store.ReleaseDecision.PodTaken): it asks the runtime nothing, cancels nothing, and finishes the
// steps that are left. A cancel then would resume roles in a pod that is gone and drop the wakes
// the record already counted. Where the teardown gave up on the record, no record names the mark:
// that attempt reads it as committed (store.ReleaseDecision.Committed), cancels nothing, asks the
// runtime again, and writes the record or gives up on it again. The release line follows the
// record's first write, so it is logged once, by the attempt whose record lands, and a teardown
// that gave up on its record logs none.
//
// A release whose launcher read the workspace first takes the pod that read found clean or
// nothing (record.IssueRelease.ReadPodUID), and whether the runtime still holds that pod is read
// under its pod lock, before the store is. Where the runtime no longer holds it, the store is read
// without a commit (store.Store.IssueRelease), which cancels a release for two causes only,
// store.ReleaseCauseOvertaken and store.ReleaseCauseUnauthorized (store.ReleaseCausePaused is the
// workspace check's alone, IssueReleaseCheck), and the daemon changes one answer of it:
// store.ReleaseActs for a mark that is neither committed nor recorded (!Committed && !PodTaken)
// becomes a cancel with store.ReleaseCauseOvertaken, since the pod in the old pod's place is one
// no read showed clean, and a line says so. Every other answer stands, and a cancel keeps the hold
// that releaseHold gives its cause:
//
//   - store.ReleaseOver, a release whose mark no row holds any more, does nothing and records no
//     hold;
//   - a cancel for store.ReleaseCauseOvertaken, where the pod was given work after the mark,
//     records workflow.IdleHoldOvertaken, the hold the changed answer records too;
//   - a cancel for store.ReleaseCauseUnauthorized, where the run the release was taken against
//     moved on, the issue left the workflow or its cleanup is reserved, records
//     workflow.IdleHoldUnauthorized;
//   - store.ReleaseActs for a mark that is committed or recorded acts, since an earlier attempt was
//     authorized to take that pod, and the teardown finishes the release as above.
//
// A teardown of the release of a pod no role can use that took nothing records no pod release and
// logs no release line, which would count one release twice, and logs instead that it found no
// Sandbox to release; it still ends the pause's hold on the pod, runs the end of the pod and
// clears the mark, which are owed whoever took the pod. Whether it took the pod is the runtime's
// own answer (runtime.IssueReleaser), not a read made before it, together with the mark's note of
// an earlier attempt that came to the runtime's first write: store.ReleaseTeardown states the rule,
// the protocol and the window it leaves. A release whose record stands took the pod. The idle
// release's teardown records its release and logs its line whatever the runtime answered.
func (r *outbox) releaseIssue(ctx context.Context, row record.OutboxRow, payload record.IssueRelease) error {
	if r.supervisor == nil {
		return errors.New("issue release executor has no claim supervisor")
	}
	releaser, ok := r.supervisor.deps.Runtime.(runtime.IssueReleaser)
	if !ok {
		// A runtime with no shared issue resources has no pod to release.
		return nil
	}
	releasing := store.IssueReleased{Issue: row.Issue, Generation: payload.Generation, Row: row.ID}
	first, err := r.trees.IssueRelease(ctx, r.project, releasing, record.OutOfWorkflow)
	if err != nil {
		return err
	}
	switch first.Act {
	case store.ReleaseOver:
		r.log.Info("outbox release teardown finished without acting: the pod's release is over",
			"row", row.ID, "issue", row.Issue)
		return nil
	case store.ReleaseCancel:
		hold, why := releaseHold(first.Cause)
		return r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why)
	}
	// The row's fence (podStands) holds the teardown to the run, the phase entry and the pod it was
	// queued for, until the release commits: a committed release is never cancelled
	// (store.Store.CancelIssueRelease refuses it), every start of the issue waits for its teardown
	// from that commit on (record's outboxInOrder), and the pod it takes is the one the commit was
	// read under. A run or an entry raised after the commit would otherwise ask every attempt for a
	// cancel the store refuses, and the teardown would never end.
	fenced := !first.Committed && !first.PodTaken
	if fenced {
		if stands, err := r.podStands(ctx, row, payload); err != nil {
			return err
		} else if !stands {
			return r.cancelOvertakenRelease(ctx, row, payload.Tree, releasePodOvertaken)
		}
	}
	// The runtime reads the store again under its pod lock, which is what orders the teardown
	// against a physical start, and that read is the one the pod is taken on: it is kept here
	// and acted on below. A runtime that takes the pod without asking leaves this read's answer
	// standing, which is the same release. That read is the teardown's point of no return, so it
	// commits the release where it acts (store.Store.CommitIssueRelease): the runtime's steps after
	// it can fail once the pod is gone, and the teardown that runs again then acts and never
	// cancels. Before the commit, the read under the lock holds the row to its issue's fence too
	// (podStands), whose failure is a cancel as a start that overtook the release is.
	//
	// Where the runtime no longer holds the pod the launcher read (record.IssueRelease.ReadPodUID),
	// that read commits nothing, since a committed release cannot be cancelled, and the daemon
	// changes one answer of it only: store.ReleaseActs for a mark that is neither committed nor
	// recorded (!Committed && !PodTaken) becomes a cancel with store.ReleaseCauseOvertaken.
	// store.ReleaseOver, a cancel the store decided (store.ReleaseCauseOvertaken or
	// store.ReleaseCauseUnauthorized, the only causes this read gives) and store.ReleaseActs for a
	// committed or recorded mark keep their answers, and a cancel keeps the hold releaseHold gives
	// its cause. The comment of releaseIssue says what each answer does.
	decision := first
	authorize := func(ctx context.Context) (bool, error) {
		if fenced {
			if stands, err := r.podStands(ctx, row, payload); err != nil || !stands {
				decision = store.ReleaseDecision{Act: store.ReleaseCancel, Cause: store.ReleaseCauseOvertaken}
				return false, err
			}
		}
		gone := payload.ReadPodUID != "" && !r.holdsPod(row.Issue, payload.ReadPodUID)
		read := r.trees.CommitIssueRelease
		if gone {
			read = r.trees.IssueRelease
		}
		inner, err := read(ctx, r.project, releasing, record.OutOfWorkflow)
		if err != nil {
			return false, err
		}
		// A release whose launcher read the workspace first takes the pod that read found clean
		// or nothing (record.IssueRelease.ReadPodUID): read here, under the pod lock, a pod that
		// took its place, or no pod at all, is one no read showed clean, and a release neither
		// committed nor recorded is cancelled as one overtaken.
		if gone && inner.Act == store.ReleaseActs && !inner.Committed && !inner.PodTaken {
			r.log.Info("outbox: the pod the release's launcher read is no longer the issue's pod; the teardown takes nothing and the release is cancelled",
				"issue", row.Issue, "readPod", payload.ReadPodUID)
			inner.Act, inner.Cause = store.ReleaseCancel, store.ReleaseCauseOvertaken
		}
		decision = inner
		return inner.Act == store.ReleaseActs, nil
	}
	// A release that suspends no role reads the two facts its own line carries — the Sandbox the
	// teardown is about to release, and the state of every claim of the issue — and reads both
	// before the teardown, because the pod and its claims are exactly what the teardown changes.
	var sandboxName string
	var claims store.ClaimStates
	if decision.SuspendsNoRole {
		sandboxName = r.issueSandboxName(row.Issue)
		if claims, err = r.trees.ClaimStatesIn(ctx, r.project, row.Issue); err != nil {
			return err
		}
	}
	// A release whose record stands has taken its pod already: this row is its teardown run
	// again after a step of its own failed (store.ReleaseDecision.PodTaken). The runtime is not
	// asked again, and the steps below finish the release; the record answers the row it wrote and
	// writes nothing. A committed release (store.ReleaseDecision.Committed) asks the runtime again.
	//
	// records is whether this teardown records its release: one whose record stands, one that
	// records it whatever the runtime answers (recordsAnyway), or one whose runtime took the pod
	// (store.ReleaseTeardown).
	records := first.PodTaken
	if !first.PodTaken {
		// recordsAnyway is whether this teardown records its release whatever the runtime answers:
		// the idle release always does, and the release of a pod no role can use does where its
		// mark says an earlier attempt came to the runtime's first write (store.ReleaseTeardown).
		// Where it does not, the runtime's callback notes that on the mark, just before the
		// runtime's first write, and once; where it does, there is nothing to note and the runtime
		// is given no callback.
		recordsAnyway := !decision.SuspendsNoRole || first.Teardown == store.TeardownReached
		var writing func(context.Context) error
		if !recordsAnyway {
			writing = func(ctx context.Context) error {
				return r.trees.NoteReleaseTeardown(ctx, r.project, row.Issue, decision.Release, store.TeardownReached)
			}
		}
		released, err := releaser.ReleaseIssue(ctx, row.Issue, payload.PodUID, authorize, writing)
		if err != nil {
			return err
		}
		switch decision.Act {
		case store.ReleaseOver:
			r.log.Info("outbox release teardown finished without acting: the pod's release was over when the runtime asked",
				"row", row.ID, "issue", row.Issue)
			return nil
		case store.ReleaseCancel:
			hold, why := releaseHold(decision.Cause)
			return r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why)
		}
		records = recordsAnyway || released
	}
	// The record of the release comes first, before the teardown's own steps that can fail: it
	// names the release's mark, so a teardown that runs again after one of them failed finishes
	// the release, does not ask the runtime again and records no second release
	// (store.Store.RecordPodRelease). A record that cannot be written is the teardown's error: the
	// mark stands, and the row runs again on the outbox's backoff, until
	// workflow.WakeHeldForRelease after the mark. The attempt at or past that bound gives up on
	// the record (recordGivenUp) and finishes the steps below, and its last write is the settle, in
	// place of the clear of the mark (settleGivenUp). A release that suspended no role records no
	// roles. The release line follows the record's first write, and a retry whose record was
	// already written logs it no second time (recordPodRelease).
	//
	// unrecorded is the record's error where this teardown gave up on the record, and nil
	// otherwise: the last write settles the release where it is set and clears the mark where it
	// is nil (clearOrSettleRelease).
	var unrecorded error
	if records {
		suspended := decision.Suspended
		if decision.SuspendsNoRole {
			suspended = nil
		}
		wrote, err := r.recordPodRelease(ctx, row.Issue, decision.Release, payload.Generation, suspended)
		if err != nil {
			if !r.recordGivenUp(decision) {
				return err
			}
			unrecorded = err
		}
		switch {
		case wrote && decision.SuspendsNoRole:
			r.log.Info("outbox: released the pod of an issue no role can use; the release suspended no role, and a role that a pause or an earlier release stopped comes back at its own next wake, in a new pod",
				"issue", row.Issue, "tree", payload.Tree, "generation", payload.Generation,
				"sandbox", sandboxName, "claims", claims)
		case wrote:
			// The check before the role stops read the workspace and found no commit on a working
			// copy or a local bookmark that origin does not hold and no working-copy change, or
			// this teardown would not run (store.IssueRelease waits for the check, and a check
			// that found work cancelled the release): the line says so, which is what tells a
			// reader of the log what every released pod held.
			r.log.Info("outbox: released the idle pod of an issue, whose workspace held no unpushed commit on a working copy or a bookmark and no working-copy change; its roles resume in the same sessions at the next wake",
				"issue", row.Issue, "tree", payload.Tree, "generation", payload.Generation)
		}
	}
	// The pod is gone, whichever act took it: the hold a project's pause had on it holds nothing
	// now (decision 13 of dispatch://INFRA-3759).
	gone := "a release's teardown deleted the pod"
	if !records {
		gone = "a release's teardown found the pod already gone"
	}
	if err := r.podDeleted(ctx, row.Issue, gone); err != nil {
		return err
	}
	// The end of its pod (podEnded) runs here, on the issue's lifecycle lane and before the
	// release's mark is cleared below, so a start queued behind the release waits for it.
	r.endPods(ctx, row.Issue)
	if decision.SuspendsNoRole {
		// No role was suspended, so the record carries none. No
		// backstop is armed either, which is the one act of the idle release this one must not
		// make: armBackstops cancels the issue's open backstops before arming at most one of
		// its own, and this release owes no wake. It
		// suspended no claim, and a claim an earlier idle release left `released` must keep the
		// backstop that release armed for it — the pod this teardown took down is not the pod
		// that claim is waiting to come back to.
		if !records {
			r.log.Info("outbox: the release found no Sandbox of the issue to release and released nothing",
				"issue", row.Issue, "tree", payload.Tree, "generation", payload.Generation, "claims", claims)
		}
		return r.clearOrSettleRelease(ctx, row.Issue, decision.Release, unrecorded)
	}
	// The pod is gone, so the backstop is armed now and not before: a release that stopped short
	// left the pod standing and needs none. Arming cancels the previous release's backstops too,
	// since that pod is gone and its backstop has nothing left to bring back.
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if err := r.armBackstops(ctx, issue); err != nil {
		return err
	}
	return r.clearOrSettleRelease(ctx, row.Issue, decision.Release, unrecorded)
}

// issueSandboxName is the name the runtime holds issue's Sandbox under, and "" where there is
// none to be had: a runtime that runs no issue pods, which is the same type assertion the boot
// makes before it attaches the idle pass (issuePods, workflowRuntime.attachIdleRelease), or one
// that no longer holds a Sandbox for this issue. It is read for the line the release of a pod
// no role can use logs, and a name that cannot be read leaves that line's Sandbox empty rather
// than failing the row: the pod is released either way, and a teardown failed for want of a
// name is one its lane would run again.
func (r *outbox) issueSandboxName(issue string) string {
	podRuntime, ok := r.supervisor.deps.Runtime.(issuePods)
	if !ok {
		return ""
	}
	name, _ := podRuntime.IssueSandbox(issue)
	return name
}

// cancelRelease undoes a release that did not finish: the resume of each claim it suspended and
// still holds is queued with the release's mark deleted, in one transaction
// (store.CancelIssueRelease). The resume is the start row a wake
// writes, which the outbox resumes a suspended claim by, so a cancelled release leaves the pod
// exactly as a wake would have left it — and leaves it durably: a resume the daemon cannot run
// now is a row its lane runs later, where a resume held in memory alone was lost with the
// daemon that was running it, and the mark it had already deleted said nothing was owed.
//
// A cancel whose issue has left the workflow queues no resume and
// deletes the mark all the same (store.CancelIssueRelease): that pod is a close's to stop, and a
// resume queued above the close's own rows would supersede them and leave the roles of a done
// issue running in a Sandbox nothing deletes.
//
// A cancel while the project is paused queues no resume: the store records each role the release
// had stopped as stopped by the pause, holds the pod, and arms the backstop of the worker of each
// open step as the stop transaction arms one (decision 12 of dispatch://INFRA-3759). The backstop
// is the idle release's own (outbox.backstop), the workers of the open steps are claims, each the
// claim the record gives the step of a role the workflow's rule names (workflow.OpenWorkers,
// record.WorkerClaim, pausedCancel), read in the cancel's transaction, and whether such a
// worker gets a backstop is the rule a release's
// backstop reads (outbox.getsBackstop, getsBackstop, its one statement): a worker that owes its
// phase nothing gets none, but for the two kinds of claim that rule keeps. A wake that a role took
// after the release recorded it is then left as the launch the pause owes that role, and the
// pause's resume runs its start. The task of that start becomes the task of a wake of a role the
// pause stopped (workflow.PausedWakeTask), since the release took no pod. While the project runs,
// the cancel drops that wake and its start instead, and the role's resume carries what the role
// must still read of it (releaseResume). Two kinds of role the release stopped keep their wake's
// start, whose task becomes the task of the same wake in the words of a release that did not
// finish (workflow.TakenOverWakeTask), paused or not: a role whose claim a close, a stop or an
// operator took over, which no cancel resumes, and a role whose stop the release's mark does not
// record, which that start brings back. A role of that second kind with no start queued, as where
// no wake of it was taken, is resumed, or recorded stopped by the pause, as a role the mark
// records is (store.CancelIssueRelease).
//
// The hold the cancel records (store.RecordPodHoldTx) commits in the cancel's own transaction,
// which CancelIssueRelease joins under its lifecycle serializer, so it is ordered with every other
// hold record: a record written after the commit, late, would end the streak a newer pass opened.
// A hold that cannot be recorded fails the cancel, and the row's lane runs it again. The line is
// the commit's hook, so a cancel whose reply is lost and that the store says committed still says
// so.
func (r *outbox) cancelRelease(ctx context.Context, issue, tree string, hold workflow.IdleHold, why string) error {
	return store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		cancelled, err := r.trees.CancelIssueRelease(ctx, r.project, issue, r.releaseResume(issue, tree), record.OutOfWorkflow,
			r.pausedCancel())
		if err != nil {
			return err
		}
		// The teardown reads a hold and not the view behind it, so its holds carry no detail.
		if err := store.RecordPodHoldTx(ctx, tx, store.PodHold{Project: r.project, Issue: issue,
			Reason: hold.String(), At: r.now().UTC()}); err != nil {
			return err
		}
		store.OnCommit(ctx, func() {
			// A release that suspended no role resumes nothing, so the empty set of resumed roles
			// is the whole story rather than a release whose claims another path took over, and
			// the line must not say that the issue's roles go on in the pod, since no role of this
			// issue is running anywhere.
			switch {
			case cancelled.SuspendsNoRole:
				r.log.Info("outbox: the release of an issue's pod that no role can use did not finish; the pod stands with every claim of it as it was",
					"issue", issue, "hold", hold.String(), "reason", why)
			case cancelled.Pause != 0:
				r.log.Info("outbox: the idle release of an issue's pod did not finish while its project is paused; its roles stay stopped by the pause in the same pod",
					"issue", issue, "hold", hold.String(), "reason", why, "pause", cancelled.Pause, "stopped", cancelled.Stopped)
			default:
				r.log.Info("outbox: the idle release of an issue's pod did not finish; its roles go on in the same pod",
					"issue", issue, "hold", hold.String(), "reason", why, "resumed", cancelled.Resumed)
			}
		})
		return nil
	})
}

// The reasons a release is cancelled where one of its rows finds the issue moved past the
// release's mark (cancelOvertakenRelease): a role stop reads the run and the phase entry
// (outlived), and the workspace check and the teardown read the pod as well (podStands).
const (
	releaseEntryOvertaken = "the issue was handed a later phase entry or run after its release was marked"
	releasePodOvertaken   = "the issue was handed a later phase entry, run or pod after its release was marked"
)

// cancelOvertakenRelease cancels the release of row's issue, marked over the pod of tree, as one a
// start overtook (workflow.IdleHoldOvertaken), where row, a row of that release, found the issue
// moved past the release's mark: why is what the row's own check read (releaseEntryOvertaken,
// releasePodOvertaken).
func (r *outbox) cancelOvertakenRelease(ctx context.Context, row record.OutboxRow, tree, why string) error {
	return r.cancelRelease(ctx, row.Issue, tree, workflow.IdleHoldOvertaken, why)
}

// pausedCancel is what a cancel of a release and a decline of one need for the case where the
// project is paused (store.ReleaseCancelPause, cancelRelease says what each part is): the moment
// by the outbox's clock, the idle release's backstop, the claims of the workers of the workflow's
// open steps (the role of each, workflow.OpenWorkers, and the claim the record gives its step,
// record.WorkerClaim over the issue's phases rows), the rule of who gets a backstop, and the
// workflow's words for the task of a wake the cancel keeps. Both build it here alone, so neither
// can leave a rule out.
func (r *outbox) pausedCancel() store.ReleaseCancelPause {
	return store.ReleaseCancelPause{
		At:       r.now(),
		Backstop: r.backstop,
		OpenWorkers: func(ctx context.Context, tx pgx.Tx, key string) ([]claim.Token, error) {
			issue, err := r.records.Issue(ctx, tx, key)
			if err != nil || issue == nil {
				return nil, err
			}
			roles := workflow.OpenWorkers(*issue)
			if len(roles) == 0 {
				return nil, nil
			}
			rows, err := r.records.Phases(ctx, tx, key)
			if err != nil {
				return nil, err
			}
			workers := make([]claim.Token, 0, len(roles))
			for _, role := range roles {
				worker, err := record.WorkerClaim(r.project, key, role, rows)
				if err != nil {
					return nil, err
				}
				workers = append(workers, worker)
			}
			return workers, nil
		},
		GetsBackstop:      r.getsBackstop,
		WakeTask:          workflow.PausedWakeTask,
		TakenOverWakeTask: workflow.TakenOverWakeTask,
	}
}

// releaseResume is the outbox row that brings one claim a cancelled release suspended back: the
// `start` row a wake writes (workflow's wakeRow), at the generation a start of the role serves on
// the issue as the cancel read it (record.Issue.GenerationOf: the tree's run for a root's
// architect), naming no phase. It carries no task where nothing happened to the role but the
// release: its process was stopped and is started again in the pod it was always in, where a
// wake's task tells a role its pod went and came back.
//
// A cancel that dropped a wake of the role, taken after the release recorded it, hands this the
// kind, the detail and the task of that wake (store.DroppedWake). A CI settlement and the backstop
// reach the role only through that task, so the resume carries it (workflow.CancelledWakeTask). A
// task in the release's words is told again in the words of a release that did not finish. A task
// in a pause's words goes as it is, since the cancel kept the pod those words name. Every other
// wake leaves the resume no task, but for the retro's wake of a gate root's architect (below). A
// reviewer's wake task ends with the daemon's two sentences of its review round, as every task the
// workflow queues for the reviewer does (workflow's queuedRow), so a reviewer's resume that carries
// one says so (RoundNamed), and its send adds no second pair.
//
// The cancel hands this the marks of a retro Legion runs after a close (store.DroppedWake.RetroRun
// and RetroWake) where that retro alone holds the pod: the retro's run, on the resume of its agent,
// and the mark of a retro's wake of a gate root's architect for a finding of it, which the start
// the cancel dropped carried. The issue is out of Legion's work, so the outbox finishes a start of
// it without acting unless the retro's record fences the start (retroHolds, retroWakeHolds), and
// the role would stay `released` in the pod that stayed. The resume carries the marks. The wake of
// a gate root's architect is a start with a wake's kind (record's validation of RetroWake), so its
// resume carries the dropped wake's kind and detail too, and its task, retold in the words of a
// release that did not finish as a kept wake's start is (workflow.TakenOverWakeTask): a task makes
// the architect's delivery a retro wake's (supervise.RetroWakeTaskID), which the send drops once
// the issue takes the wake no more.
func (r *outbox) releaseResume(issue, tree string) store.ReleaseWokenRow {
	return func(role claim.Role, run store.IssueRun, wake store.DroppedWake) (store.IdleReleaseRow, error) {
		read := record.Issue{Key: issue, Generation: run.Generation, TreeGeneration: run.TreeGeneration, HoldsGate: run.HoldsGate}
		task := workflow.CancelledWakeTask(wake.Kind, wake.Detail, wake.Task)
		if wake.RetroWake {
			task = workflow.TakenOverWakeTask(wake.Kind, wake.Detail, wake.Task)
		}
		start := record.SuperviseRequest{Op: "start", Tree: tree, Role: role, Generation: read.GenerationOf("start", role), Task: task,
			RoundNamed: task != "" && role == claim.RoleReviewer, RetroRun: wake.RetroRun}
		if wake.RetroWake {
			start.RetroWake, start.WakeKind, start.WakeDetail = true, wake.Kind, wake.Detail
		}
		row, err := record.NewOutboxRow(issue, start, r.now())
		if err != nil {
			return store.IdleReleaseRow{}, fmt.Errorf("encode the resume of %s's %s: %w", issue, role, err)
		}
		return store.IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload}, nil
	}
}

// podsProvision is whether the runtime provisions each claim's workspace in the claim's own pod
// (C4): then the daemon provisions and removes none on its host.
func (r *outbox) podsProvision() bool { return r.supervisor.deps.Runtime.ProvisionsWorkspaces() }

// provisionWorkspace provisions issue's workspace in the repository its record names, at the
// default branch the record names, as the implement App for that repository's owner.
func (r *outbox) provisionWorkspace(ctx context.Context, issue record.Issue) error {
	if r.podsProvision() {
		return nil
	}
	repo, err := issue.Repository()
	if err != nil {
		return fmt.Errorf("provision workspace for %s: %w", issue.Key, err)
	}
	return r.provisionIn(ctx, issue.Key, repo, issue.DefaultBranch, false)
}

// ensureWorkspace provisions key's workspace when a launch finds it missing, not checked out, or
// whole with a checkout marker left on it on the daemon's host (the launch's spec,
// specs.ensureWorkspace): a claim resumed, relaunched or recovered rather than created, whose
// workspace this host never had — its issue ran in another runtime's pods before — or no longer
// has, or whose checkout failed or was cut short (a provision registers a workspace with no files
// and checks it out after, workspace.Provision), where the pane would start in an empty working
// copy, or whose provision stopped after its checkout ended and before it removed the workspace's
// checkout marker (workspace.HasCheckoutMarker). A pane must not start beside that marker: an
// agent's later clear of the workspace's sparse patterns would then read to the next provision as a
// checkout that never finished, which it resets, the agent's files and the issue's bookmark with
// it. A whole workspace with no marker is left as it is. Provisioning checks out the issue's branch
// legion/<KEY> when GitHub has it, and starts at defaultBranch otherwise; on a workspace already
// there it finishes the checkout, or removes the marker a whole one still carries
// (workspace.Provision). The workspace is read under the issue's turn (provisionIn), so a launch
// never reads one the issue's provision is still making.
func (r *outbox) ensureWorkspace(ctx context.Context, key string, repo ghrepo.Repository, defaultBranch string) error {
	if r.podsProvision() {
		return nil
	}
	return r.provisionIn(ctx, key, repo, defaultBranch, true)
}

// ensureReviewClone makes key's reviewer's own clone (workspace.ProvisionReviewClone), or brings
// the one there to head, the head of key's pull request the launch read from the store ("" where
// it records none), at every reviewer launch on the daemon's host (the launch's spec,
// specs.ensureReviewClone), after ensureWorkspace has made sure of the shared clone it is cloned
// from. It takes the issue's turn, as a provision of the issue's workspace does, so it never reads
// a shared clone that the issue's own provision is still making, and hands the clone the
// repository's store lock and the checkout places a provision takes (provisionIn). A head the
// shared clone lacks is fetched from GitHub, at the repository the issue's record names, straight
// into a review clone made for it, with the implement App's read lease of the owner GitHub holds
// the repository under now, minted only when that fetch runs, under the store lock, as
// provisionIn mints its own (workspace.OriginWithToken); nothing of the shared clone's
// configuration is read by that fetch. What the clone logs, a stale lock it removed or a clone it
// made again, is a warning.
func (r *outbox) ensureReviewClone(ctx context.Context, key string, repo ghrepo.Repository, defaultBranch, head string) error {
	if r.podsProvision() {
		return nil
	}
	located, err := workspace.Location(r.stateDir, repo, key)
	if err != nil {
		return fmt.Errorf("provision the review clone of %s: %w", key, err)
	}
	dir, err := workspace.ReviewLocation(r.stateDir, repo, key)
	if err != nil {
		return fmt.Errorf("provision the review clone of %s: %w", key, err)
	}
	mint := func() (string, error) {
		if r.tokens == nil {
			return "", errors.New("supervise executor has no GitHub App token manager")
		}
		served := r.repositories.serving(repo)
		lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner())
		if err != nil {
			return "", fmt.Errorf("mint the implement App's read token for %s to fetch the head %s reviews: %w", served, key, err)
		}
		return lease.Token, nil
	}
	issue, releaseIssue := r.provisions.issues.take(located.Dir)
	defer releaseIssue()
	issue.Lock()
	defer issue.Unlock()
	store, releaseStore := r.provisions.stores.take(located.Clone)
	defer releaseStore()
	if err := r.provisionReview(ctx, workspace.ReviewRequest{
		Clone: located.Clone, Dir: dir, Repo: repo, Issue: key, DefaultBranch: defaultBranch, Head: head,
		Origin:    workspace.OriginWithToken(workspace.GitHubURL(repo), mint, r.stateDir),
		StoreLock: store, CheckoutSlot: r.provisions.slot,
		Log: func(line string) { r.log.Warn("review clone: "+line, "issue", key) },
	}); err != nil {
		return fmt.Errorf("provision the review clone of %s: %w", key, err)
	}
	return nil
}

// unprovisioned is why key's workspace, working, needs a provision before a launch works in it, or
// "" when it is whole and carries no checkout marker: its directory is absent from the daemon's host
// ("missing"), its checkout never finished ("not checked out", checkedOut), or its checkout
// finished and the marker its provision removes after that is still there ("checkout marker left",
// workspace.HasCheckoutMarker), which the provision then removes before the pane starts, as an
// issue pod's provision at each pod start removes it.
func (r *outbox) unprovisioned(ctx context.Context, key string, working workspace.Workspace) (string, error) {
	if _, err := os.Stat(working.Dir); errors.Is(err, os.ErrNotExist) {
		return "missing", nil
	} else if err != nil {
		return "", fmt.Errorf("read the workspace of %s: %w", key, err)
	}
	whole, err := r.checkedOut(ctx, working)
	if err != nil {
		return "", fmt.Errorf("read whether the workspace of %s finished its checkout: %w", key, err)
	}
	if !whole {
		return "not checked out", nil
	}
	marked, err := workspace.HasCheckoutMarker(working.Dir)
	if err != nil {
		return "", fmt.Errorf("read whether the workspace of %s kept a checkout marker: %w", key, err)
	}
	if marked {
		return "checkout marker left", nil
	}
	return "", nil
}

// provisionIn provisions key's workspace in repo, at defaultBranch for an issue with no branch, as
// the implement App for repo's owner; with onlyMissing, only when the workspace is still missing,
// not checked out, or whole with a checkout marker left on it once this provision's turn comes
// (unprovisioned), so two launches that both need it provision it once, and the provision removes
// a leftover marker before the launch's pane starts. Provisions of one issue take turns; once it
// has its turn, a provision runs beside other issues' provisions, handed its repository's store
// lock (provisionLocks.stores) and the wait for one of the provisionConcurrency checkout places
// (provisionLocks.slot), which workspace.Provision takes for the checkout alone, once it has let
// the store lock go. The order is issue turn, store lock, checkout place, and nothing that holds a
// place waits on a store lock, so the three never wait in a cycle, and a provision waiting on its
// repository's store lock holds no place another repository's checkout needs.
func (r *outbox) provisionIn(ctx context.Context, key string, repo ghrepo.Repository, defaultBranch string, onlyMissing bool) error {
	located, err := workspace.Location(r.stateDir, repo, key)
	if err != nil {
		return fmt.Errorf("provision workspace for %s: %w", key, err)
	}
	issue, releaseIssue := r.provisions.issues.take(located.Dir)
	defer releaseIssue()
	issue.Lock()
	defer issue.Unlock()
	if onlyMissing {
		found, err := r.unprovisioned(ctx, key, located)
		if err != nil || found == "" {
			return err
		}
		r.log.Warn("provisioning the workspace a claim's launch found missing, not checked out or still marked", "issue", key, "repository", repo.String(), "found", found)
	}
	if r.tokens == nil {
		return errors.New("supervise executor has no GitHub App token manager")
	}
	// The token is minted when the provision opens GitHub, under the repository's store lock
	// (workspace.FromGitHub), never here: a provision may wait on that lock behind its
	// repository's whole queue, longer than a cached token has left to live. Its owner is the one
	// GitHub holds the repository under now (serving), since a configured rename's transfer moved
	// the repository onto that owner's installation; the address below stays the repository the
	// record names. GitHub's own documentation of a transfer says "All links to the previous
	// repository location are automatically redirected to the new location. When you use `git
	// clone`, `git fetch`, or `git push` on a transferred repository, these commands will
	// redirect to the new repository location or URL", so the clone this provisions reaches the
	// repository under either name — and the name it keeps is what this issue's workspace, its
	// shared clone and, under the Sandbox runtime, its pod's feed and repository cache are keyed
	// by, which a rename must not move.
	served := r.repositories.serving(repo)
	mint := func() (string, error) {
		lease, err := r.tokens.Token(ctx, appauth.Implement, served.Owner())
		if err != nil {
			return "", fmt.Errorf("mint the implement App token for %s to provision %s: %w", served, key, err)
		}
		return lease.Token, nil
	}
	store, releaseStore := r.provisions.stores.take(located.Clone)
	defer releaseStore()
	if _, err := r.provision(ctx, workspace.Request{
		StateDir: r.stateDir, Repo: repo, Issue: key, DefaultBranch: defaultBranch, CredentialHelper: workspace.GitHubCredentialHelper,
		Source:       workspace.FromGitHub(mint, r.stateDir),
		Log:          func(line string) { r.log.Warn("provisioning: "+line, "issue", key) },
		StoreLock:    store,
		CheckoutSlot: r.provisions.slot,
	}); err != nil {
		return fmt.Errorf("provision workspace for %s: %w", key, err)
	}
	return nil
}

// seedGate reads the document a gate was registered on and applies what Dispatch shows there
// (seedGateDocument), then, for a step an ancestor's approval opened, the ancestor's reviews of the
// version that approval is of (seedGateBasis). The root's own document is read first: a newer
// version of it closes the step and ends its basis, and a step that no longer stands on a basis
// reads no ancestor. Neither read moves a step that stands open on an ancestor's approval except
// as the root's own document moves it (dispatch://INFRA-3320, R3): the read of the registered
// version returns at it, and a person's changes request on the ancestor's version, made after the
// approval, is passed on with the step left open.
func (r *outbox) seedGate(ctx context.Context, row record.OutboxRow, payload record.GateSeed) error {
	if r.dispatch == nil {
		return errors.New("gate seed executor has no Dispatch client")
	}
	if err := r.seedGateDocument(ctx, row, payload); err != nil {
		return err
	}
	return r.seedGateBasis(ctx, row, payload)
}

// seedGateDocument reads the issue the row names, then the approval of the document the gate seed
// names, and applies what it finds as the event that would have carried it.
func (r *outbox) seedGateDocument(ctx context.Context, row record.OutboxRow, payload record.GateSeed) error {
	// The issue is read before the approval, as register_gate reads it, so every event the
	// approval's read does not show has a later sequence than the issue's last_seq (since): Dispatch
	// gives an issue's events their sequence in commit order. A failed read is the row's error, as
	// a failed read of the approval is, and the seed is retried on its backoff. The read's own time
	// is taken before the approval too, so the verdict it carries is marked no earlier than the
	// moment Dispatch gave it.
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return fmt.Errorf("read Dispatch issue %s before the approval of %s: %w", row.Issue, payload.ArtifactID, err)
	}
	since, readAt := issue.LastSeq, r.now().UTC()
	approval, err := r.dispatch.Approval(ctx, payload.ArtifactID)
	if err != nil {
		return fmt.Errorf("read Dispatch approval %s: %w", payload.ArtifactID, err)
	}
	// The version Dispatch holds is the current one, even one the architect did not see: approved
	// there, the gate opens at it; changes requested on it, the gate closes with the reason, which
	// tells the architect unless the gate already records that review as told; otherwise a later
	// version still moves the gate to it, closed. A review carries its place in the issue's Dispatch
	// event log (Seq, At), which identifies it in the told record, places it against a root's wait,
	// and names it in the fact's id, so a second registration of one version in one generation,
	// whose seed reads a newer review, is not dropped as the first seed's. A version carries no
	// place; it says instead whether the read showed the approval request waiting on the agent
	// (RequestWaitsOnAgent), as a newer version leaves it, which is what lets it answer a root
	// waiting on its gate. A document Dispatch shows below the version the seed was queued at has a
	// gate above any version Dispatch wrote (a daemon that registered the caller's version unchecked
	// could record one), so the seed resets the gate to Dispatch's version with what it read there
	// (intake.GateAboveDispatch). A review also names its reviewer, since the seed is not fenced on
	// the issue's own run and its review may meet a parked tree.
	//
	// The fact is a read (intake.DispatchArtifact.Latest), so a row in hash mode that a Dispatch
	// sending no digest field reads returns to version mode (R3 of dispatch://INFRA-6065). What it
	// records is the one rule register_gate applies too (intake.ReadApproval), so the two record
	// the same of one Dispatch body. Where Dispatch sends digest_owed, the read is of its verdict
	// (R3, "A read"): the approval it shows, at the version approved (approval.version), never the
	// latest, with the review's mark and its reviewer, or a changes request of the latest version
	// as above, or else the latest version; and, where no digest is owed, the verdict at the latest
	// version (dispatch.Approval.Stands), marked by the read as register_gate marks its own: the
	// issue's last_seq read before the approval (since) and the read's own time, each raised to the
	// review's where Dispatch's runs ahead, so no review the read shows is marked after the
	// verdict, and every event the read does not show, a review whose transaction began before the
	// read and committed after it among them, has a later sequence and is ordered after the
	// verdict, in either order the two reach the row. A Dispatch that gives no sequence leaves the
	// read's time alone, which record.EventMark.After orders as it did before Dispatch kept the
	// sequence. Such a read is applied whatever it shows, so a read of the version registered still
	// gives the verdict, a false one among them.
	//
	// The fact is keyed by the issue Dispatch names the document on, so the read of a carried
	// copy's document reaches the copy as its old root's event does (workflow's copyTakes), and the
	// old root's own gate as its own. Such a copy is never reset: the old root's versions move on
	// their own, past any the copy holds. Its verdict's sequence floor is the newest review the read
	// shows (approval.Seq), a place in the old root's event log, where an event the read did not
	// show, an approval among them, commits with a higher sequence; the issue read is of the copy,
	// whose last_seq is no place in that log, so it stays out of the floor.
	carried := approval.IssueKey != "" && approval.IssueKey != row.Issue
	read := intake.ReadApproval(approval, since, readAt, carried)
	verdict := approval.DigestOwed != nil
	if read.Kind == intake.DispatchArtifactVersion && !verdict && approval.LatestVersion == payload.Version {
		return nil
	}
	fact := intake.DispatchArtifact{Key: cmp.Or(approval.IssueKey, row.Issue), ArtifactID: payload.ArtifactID, Kind: read.Kind, Version: read.Version,
		Reason: read.Reason, Mark: read.Mark, Actor: read.Actor, Latest: approval.LatestVersion, RequestWaitsOnAgent: approval.AskID != "" && approval.WaitingOn == "agent",
		DigestOwed: read.DigestOwed, Verdict: read.Verdict, VerdictMark: read.VerdictMark, CurrentSHA256: read.CurrentSHA256}
	found := ""
	if verdict {
		// The id names the latest version too: a read of an approval below it carries its version
		// apart from the latest. It names no part of the verdict's mark, so a later read that finds
		// the same review, digest and verdict is the same fact, whatever its time and since.
		found = fmt.Sprintf(":latest:%d", approval.LatestVersion) + approval.DigestFound()
	}
	if approval.LatestVersion < payload.Version && !carried {
		id := fmt.Sprintf("gate-above:%s:%d:%s:%s:%d:%s:%d:%d", row.Issue, payload.Generation, payload.Step, payload.ArtifactID, payload.Version, fact.Kind, fact.Version, fact.Mark.ID()) + found
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.GateAboveDispatch{Generation: payload.Generation, Above: payload.Version, Read: fact}, r.handlers...); err != nil {
			return fmt.Errorf("reset the gate of %s to the version Dispatch holds: %w", row.Issue, err)
		}
		return nil
	}
	id := fmt.Sprintf("gate-seed:%s:%d:%s:%s:%s:%d:%d", row.Issue, payload.Generation, payload.Step, payload.ArtifactID, fact.Kind, fact.Version, fact.Mark.ID()) + found
	// A version fact carries no mark, so its id also says whether the read showed the request with
	// the agent: a later seed of the same version that finds it moved there is another fact, not a
	// duplicate of one that answered nothing.
	if fact.Kind == intake.DispatchArtifactVersion && fact.RequestWaitsOnAgent {
		id += ":with-agent"
	}
	_, err = intake.ApplyOutboxFact(ctx, r.pool, id, fact, row.Issue, payload, r.handlers...)
	if err != nil {
		return fmt.Errorf("apply approved gate seed for %s: %w", row.Issue, err)
	}
	return nil
}

// seedGateBasis reads, for the step of the row's issue the seed names when it stands open on an
// ancestor's approval (record.DesignGate.OnBasis) on the document the seed names, the ancestor's
// reviews of the version the basis names, and applies each person's changes request on it that
// Dispatch recorded after the approval the step opened on (workflow.BasisChangesRequest, the test
// the live event passes too), oldest first, with the reason the person gave, as a fact of its own
// (intake.BasisChangesRead): a changes request whose event came between register_gate's read and
// the registration's commit, or never came, still reaches the root's architect and the
// ancestor's, naming that reason. The workflow tells each review once, whatever else carried it,
// and leaves the step open. A step on no basis, or on a basis no such review stands on, reads
// nothing more. The document's approval is read as well, for the sequence of the newest review,
// which the review list does not carry.
func (r *outbox) seedGateBasis(ctx context.Context, row record.OutboxRow, payload record.GateSeed) error {
	step := payload.Step.OrSpec()
	var gate *record.DesignGate
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := r.records.GatesOf(ctx, tx, row.Issue)
		if held, ok := gates[step]; ok {
			gate = &held
		}
		return err
	}); err != nil {
		return fmt.Errorf("read the design gate of %s: %w", row.Issue, err)
	}
	if gate == nil || !gate.OnBasis() || gate.ArtifactID != payload.ArtifactID {
		return nil
	}
	basis := *gate.Basis
	reviews, err := r.dispatch.Reviews(ctx, basis.ArtifactID)
	if err != nil {
		return fmt.Errorf("read Dispatch reviews of %s, the basis of %s: %w", basis.ArtifactID, row.Issue, err)
	}
	var asked []dispatch.Review
	for _, review := range slices.Backward(reviews) {
		if workflow.BasisChangesRequest(*gate, review.State == "changes_requested", review.Version, review.Actor, record.EventMark{At: review.At}) {
			asked = append(asked, review)
		}
	}
	if len(asked) == 0 {
		return nil
	}
	approval, err := r.dispatch.Approval(ctx, basis.ArtifactID)
	if err != nil {
		return fmt.Errorf("read Dispatch approval %s, the basis of %s: %w", basis.ArtifactID, row.Issue, err)
	}
	for _, review := range asked {
		read := basisReview(review, approval)
		id := fmt.Sprintf("basis-changes:%s:%d:%s:%s:%d:%d", row.Issue, payload.Generation, step, basis.ArtifactID, basis.Version, read.Mark.ID())
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.BasisChangesRead{Issue: row.Issue, Step: step, Generation: payload.Generation,
			BasisArtifactID: basis.ArtifactID, BasisVersion: basis.Version, Changes: read}, r.handlers...); err != nil {
			return fmt.Errorf("apply the gate seed's read of the basis of %s: %w", row.Issue, err)
		}
	}
	return nil
}

// basisReview is review as a seed's fact carries it (intake.BasisReview): its time, who gave it
// and the reason it gave, and, where it is the review the document's approval shows, that
// approval's sequence, which the review list does not carry.
func basisReview(review dispatch.Review, approval dispatch.Approval) intake.BasisReview {
	read := intake.BasisReview{Mark: record.EventMark{At: review.At}, Actor: review.Actor, Reason: review.Reason}
	if approval.Version != nil && *approval.Version == review.Version && approval.State == review.State && approval.At.Equal(review.At) {
		read.Mark.Seq = approval.Seq
	}
	return read
}

// seedPendingBasis reads, for the row's issue, a root whose step waits, closed, on an ancestor's
// approval request (record.PendingBasisSeed), Dispatch's state of the ancestor's document and
// issue, and of the request's close where the document's approval shows it closed (readBasis),
// and applies the read as a fact of its own (intake.PendingBasisRead), never the gate seed's, so
// the read reaches the root's step alone and not the ancestor's own gate. It is the one read that
// opens or ends such a wait: the registration queues it, the boot queues it for every such step,
// and every event that is a cue for the step queues it (workflow's pendingBasisCue). The workflow
// judges it by its one verdict (workflow's judgeBasisRead): the person's approval of the version,
// as the document's latest review of its latest version, opens the step on an ancestor that still
// meets R1's first condition, and a changes request on that version, a newer version of the
// document, the request no longer open, which the end names with whoever closed it, or the
// ancestor's leave ends the wait. The workflow applies the fact only while the step still waits on
// that request and registration in that generation, so a read of a wait that has opened or ended
// since changes nothing. The fact's id names the step, the request, the registration it reads for
// (the seed's RegisteredAt, which record.PendingBasisSeedOf normalized once as it queued the seed)
// and what the read found (basisReadFound), so the same read again of the same wait is a
// duplicate, while a read of a later registration on the same request or a read that finds
// anything else, another closer included, is a fact of its own. A failed read, of any of the
// three, is the row's error, and the row is retried on its backoff (permanentRefusal names no
// pending-basis seed): no event waits on it.
func (r *outbox) seedPendingBasis(ctx context.Context, row record.OutboxRow, payload record.PendingBasisSeed) error {
	if r.dispatch == nil {
		return errors.New("pending-basis seed executor has no Dispatch client")
	}
	read, err := readBasis(ctx, r.dispatch, payload)
	if err != nil {
		return err
	}
	fact := intake.PendingBasisRead{Issue: row.Issue, Step: payload.Step, Generation: payload.Generation, RegisteredAt: payload.RegisteredAt,
		ArtifactID: payload.ArtifactID, BasisArtifactID: payload.BasisArtifactID, BasisVersion: payload.BasisVersion, Ask: payload.Ask, Read: read}
	id := fmt.Sprintf("pending-basis:%s:%d:%s:%s:%d:%s:%d:%s", row.Issue, payload.Generation, payload.Step, payload.Ask, payload.RegisteredAt.UnixMicro(),
		payload.BasisArtifactID, payload.BasisVersion, basisReadFound(read))
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, fact, r.handlers...); err != nil {
		return fmt.Errorf("apply the pending-basis seed of %s: %w", row.Issue, err)
	}
	return nil
}

// readBasis is Dispatch's state now of what seed's step waits on, closed (intake.BasisRead): the
// approval of the ancestor's document the seed names, and the issue Dispatch names the document
// on, read as register_gate reads it. Where that approval shows the request the step waits on no
// longer open with no approval of the version (workflow.RequestClosed), and there alone, it reads
// that request by its id as well (dispatch.Client.Ask), for who closed it and how
// (intake.BasisRead.Closed): every other read makes two calls of Dispatch and this one three. A
// request the third call shows still open is no close Dispatch shows: its approval and its ask
// were read either side of a reopen that restored it, so that read is an error, and the seed's
// next run reads all three again.
func readBasis(ctx context.Context, client dispatch.Client, seed record.PendingBasisSeed) (intake.BasisRead, error) {
	approval, err := client.Approval(ctx, seed.BasisArtifactID)
	if err != nil {
		return intake.BasisRead{}, fmt.Errorf("read Dispatch approval %s: %w", seed.BasisArtifactID, err)
	}
	ancestor, err := client.IssueRow(ctx, approval.IssueKey)
	if err != nil {
		return intake.BasisRead{}, fmt.Errorf("read Dispatch issue %s, the ancestor whose document %s is: %w", approval.IssueKey, seed.BasisArtifactID, err)
	}
	read := intake.BasisRead{Approval: approval, Ancestor: intake.AncestorRead{Status: ancestor.Status, HandedOver: ancestor.HandedOver}}
	if !workflow.RequestClosed(approval, seed.BasisVersion, seed.Ask) {
		return read, nil
	}
	ask, err := client.Ask(ctx, seed.Ask)
	if err != nil {
		return intake.BasisRead{}, fmt.Errorf("read Dispatch ask %s, the approval request of version %d of %s that its approval shows closed: %w",
			seed.Ask, seed.BasisVersion, seed.BasisArtifactID, err)
	}
	if ask.State == "open" {
		return intake.BasisRead{}, fmt.Errorf("Dispatch shows approval request %s of version %d of %s open, though the document's approval shows it closed",
			seed.Ask, seed.BasisVersion, seed.BasisArtifactID)
	}
	read.Closed = &intake.BasisClose{Actor: ask.ClosedBy, State: ask.State}
	return read, nil
}

// basisReadFound names what read found, for the id of the fact that carries it: the document's
// approval state, its latest version, the version and the place of its latest review and who gave
// it, the request open on it, the ancestor's status and label, for a read of the request's close,
// who closed it and its state, and what the read found of Dispatch's hash gate where Dispatch
// sends it (dispatch.Approval.DigestFound). Two reads that name the same found the same, which the
// workflow judges alike.
func basisReadFound(read intake.BasisRead) string {
	approval := read.Approval
	version := 0
	if approval.Version != nil {
		version = *approval.Version
	}
	closer, closed := "", ""
	if read.Closed != nil {
		closer, closed = read.Closed.Actor.Name(), read.Closed.State
	}
	return fmt.Sprintf("%s:%d:%d:%d:%s:%s:%s:%t:%s:%s", approval.State, approval.LatestVersion, version, record.EventMark{Seq: approval.Seq, At: approval.At}.ID(),
		approval.By.Name(), approval.AskID, read.Ancestor.Status, read.Ancestor.HandedOver, closer, closed) + approval.DigestFound()
}

// seedReparent reads, for the row's issue, an issue in Legion's work whose Dispatch parent changed
// (record.ReparentSeed, R18 of dispatch://INFRA-3320), whether R1's path is open on its new parent
// (R1 and R2; reparentBasisVersion), and applies what it read as a fact (intake.ReparentRead),
// whose workflow handler queues one reparented notice for each distinct architect among the
// issue's own, the one above it before and the one above it now. The read decides only the words:
// a parent R1's path is closed on, and a move to no parent, get no word of it. A row of
// INFRA-4728's shape is read and applied the same way, and the handler reads what it lacks from
// the record. The fact's id is the row's, so a run of the same row again is a duplicate, and the
// seed of a later move is a fact of its own.
//
// While the seed waits on the chain of its new parent (workflow.ReparentChainPending), each
// attempt notes that parent for R16's re-read (noteUnknownChain), which reads it and the links
// above it from Dispatch and applies what it read, so a later attempt finds the chain known: no
// admission pass need reach that parent, since the issue may stand at phase done after a close
// that landed with its move. A seed a later move superseded, one made out of Legion's work among
// them, waits on no parent, and its first attempt applies it. The re-read holds a noted key once,
// on its own backoff, so a note at each attempt adds no Dispatch read.
func (r *outbox) seedReparent(ctx context.Context, row record.OutboxRow, payload record.ReparentSeed) error {
	if r.dispatch == nil {
		return errors.New("re-parent seed executor has no Dispatch client")
	}
	// Wait before reading Dispatch. The workflow checks again when the fact applies,
	// because the copy can change while this executor is reading the parent.
	var version int
	if payload.Parent != "" {
		var pending bool
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			pending, err = workflow.ReparentChainPending(ctx, tx, r.records, row.Issue, payload)
			return err
		}); err != nil {
			return fmt.Errorf("read the chain for the re-parent seed of %s: %w", row.Issue, err)
		}
		if pending {
			if r.noteUnknownChain != nil {
				r.noteUnknownChain(payload.Parent)
			}
			return wait.Errorf("re-parent seed of %s waits for the chain of %s: %w", row.Issue, payload.Parent, record.ErrChainUnknown)
		}
		var err error
		if version, err = r.reparentBasisVersion(ctx, payload.Parent); err != nil {
			return err
		}
	}
	id := fmt.Sprintf("reparent-seed:%s:%d", row.Issue, row.ID)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.ReparentRead{Issue: row.Issue, Seed: payload, BasisVersion: version}, r.handlers...); err != nil {
		return fmt.Errorf("apply the re-parent seed of %s: %w", row.Issue, err)
	}
	return nil
}

// reparentBasisVersion is the version of parent's primary document that R1's path can rest a
// child root on, 0 where the path is closed: parent carries the legion label, Dispatch shows it
// not accepted (record.AcceptedStatus), a person's approval of its primary document stands for its
// latest version (dispatch.Approval.Stands, R5 of dispatch://INFRA-6065), whatever version that
// person approved, and that latest version marks a requirement block that names an id, as
// register_gate reads one (dispatchblocks.RequirementIDs). The version is that latest one, the
// version a basis names (api's registrationBasis).
func (r *outbox) reparentBasisVersion(ctx context.Context, parent string) (int, error) {
	issue, err := r.dispatch.IssueRow(ctx, parent)
	if err != nil {
		return 0, fmt.Errorf("read Dispatch issue %s, a new parent: %w", parent, err)
	}
	if !dispatch.CarriesLegionLabel(issue.Labels) || record.AcceptedStatus(issue.Status) || issue.PrimaryArtifactID == "" {
		return 0, nil
	}
	approval, err := r.dispatch.Approval(ctx, issue.PrimaryArtifactID)
	if err != nil {
		return 0, fmt.Errorf("read Dispatch approval %s, the primary document of %s: %w", issue.PrimaryArtifactID, parent, err)
	}
	if !approval.Stands() || !approval.By.Person() {
		return 0, nil
	}
	version := approval.LatestVersion
	markdown, err := r.dispatch.DocumentVersion(ctx, issue.PrimaryArtifactID, version)
	if err != nil {
		return 0, fmt.Errorf("read version %d of %s, the primary document of %s: %w", version, issue.PrimaryArtifactID, parent, err)
	}
	if len(dispatchblocks.RequirementIDs(markdown)) == 0 {
		return 0, nil
	}
	return version, nil
}

// issueLaunch is what a launch reads of its issue on the Dispatch chain as the copy shows it now
// (launchOn): tree, the gate root its launch names (record.Chains.StateTree: the issue's gate root
// while it is in Legion's work, R22 of dispatch://INFRA-3320), "" where the chain is unknown;
// holdsGate, whether it holds its own design gate (record.Chains.HoldsOwnGate, R15: a root, or an
// issue that ran as one and keeps its gate under a parent in Legion's work); and root, whether the
// owner walk from its parent ends at the issue itself (record.OwningIssue), so that its architect
// is its tree's root architect and is launched with a root's prompt (workerSpawnSpec, R18). A
// start reads it (launchOf), and so does the running architects' pass (workflowRuntime.gateRoots).
type issueLaunch struct {
	tree      string
	holdsGate bool
	root      bool
}

// launchOn is key's issueLaunch over chains, and the zero issueLaunch, its tree "", on a chain the
// copy cannot show to its top: an unknown chain makes no root (R16 of dispatch://INFRA-3320), and
// StateTree there names key itself wherever the read reached no issue above it that holds its
// gate, so nothing a launch names is read of it.
//
// root needs no reading of the architect claims the owner walk weighs: on a known chain the walk
// from key's parent ends at an issue above key wherever one is in Legion's work (that issue, one
// above it, or its gate root), and at key's own gate root, key itself where key holds its own gate,
// where none is.
func launchOn(chains *record.Chains, key string) issueLaunch {
	if !chains.Chain(key).Known() {
		return issueLaunch{}
	}
	tree := chains.StateTree(key)
	return issueLaunch{tree: tree, holdsGate: chains.HoldsOwnGate(key), root: chains.IsRoot(key) && tree == key}
}

// launchOf reads issue's launch (launchOn) in a read-only transaction of its own just before a
// start acts, as every fence of a row is.
func (r *outbox) launchOf(ctx context.Context, issue record.Issue) (issueLaunch, error) {
	var launch issueLaunch
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		chains, err := record.ReadChainsOf(ctx, tx, r.records, issue.Project, []string{issue.Key})
		if err != nil {
			return err
		}
		launch = launchOn(chains, issue.Key)
		return nil
	}); err != nil {
		return issueLaunch{}, fmt.Errorf("read the gate root of %s: %w", issue.Key, err)
	}
	return launch, nil
}

// gateAbove is the design gate of an issue's gate root as a hold of a row reads it just before the
// row acts (readGateAbove): root is the gate root, the nearest issue at or above the issue in
// Legion's work that holds its own gate on the Dispatch chain (record.Chains.StateTree), so every
// issue under that root reads the same rows; ownGate says whether that root is the issue itself
// (record.Chains.HoldsOwnGate); rows are the root's rows by step; and rootIssue is the root's
// record as the same read holds it (record.Chains.Record), nil where the record holds no issue of
// it. The read of Dispatch that follows a gate the record shows open reads its steps from rows and
// the generation of each seed it queues from rootIssue (designGateStandsInDispatch).
type gateAbove struct {
	root      string
	ownGate   bool
	rows      map[record.DesignStep]record.DesignGate
	rootIssue *record.Issue
}

// readGateAbove reads issue's gateAbove in a read-only transaction of its own, as every other
// fence of a row is read.
func (r *outbox) readGateAbove(ctx context.Context, issue record.Issue) (gateAbove, error) {
	var above gateAbove
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		chains, err := record.ReadChainsOf(ctx, tx, r.records, issue.Project, []string{issue.Key})
		if err != nil {
			return err
		}
		above.root = chains.StateTree(issue.Key)
		above.ownGate = above.root == issue.Key && chains.HoldsOwnGate(issue.Key)
		if held, recorded := chains.Record(above.root); recorded {
			above.rootIssue = &held
		}
		above.rows, err = r.records.GatesOf(ctx, tx, above.root)
		return err
	}); err != nil {
		return gateAbove{}, fmt.Errorf("read the design gate above %s: %w", issue.Key, err)
	}
	return above, nil
}

// designGateClosed says whether the record shows the design gate of the issue's gate root closed
// for a role other than the merger, for a caller that reads no Dispatch after it: a held message's
// wake of a released role that is no merger (deliverHeld). It is closed when a step the tree is
// gated on holds a row no approval has opened (classify.StandingGate, the first such step in the
// configured order), the rule the message of a gate that closed or opened reads too, but for a row
// that owes Dispatch's digest, which reads closed here and is told nothing (workflow's
// tellGateMoved, standingGateTold), so the hold keeps no role from a message after it was told the
// gate opened. The steps are the deployment's and a criteria row the gate root's architect
// registered beside a deployment of spec alone (record.TreeSteps). A gate root with no row for a
// step — nothing registered one, or the project's design gate is off, which registers it approved
// — holds nothing on that step: no role was told of a gate the record does not know. root is the
// gate root read, for the wait's words. The merger's own hold is mergeHold.
func (r *outbox) designGateClosed(ctx context.Context, issue record.Issue) (root string, closed bool, err error) {
	above, err := r.readGateAbove(ctx, issue)
	if err != nil {
		return "", false, err
	}
	_, closed = classify.StandingGate(r.gatedSteps, above.rows)
	return above.root, closed, nil
}

// mergeHold is what holds the merge of issue now (classify.MergeHold over the rows of its gate
// root, readGateAbove): the gate read, the step that holds the merge ("" for none) and whether a
// row of that step is registered. An issue that holds its own gate and none of whose rows has
// ever stood open is held by a gated step that has no row, as its start is, unless a hand-over of
// the release before carried it in without a gate, which its own record says; every other issue
// is held by a registered step that no approval has opened, as designGateClosed reads it. The gate
// it read is returned for the read of Dispatch that follows (designGateStandsInDispatch).
func (r *outbox) mergeHold(ctx context.Context, issue record.Issue) (above gateAbove, step record.DesignStep, registered bool, err error) {
	above, err = r.readGateAbove(ctx, issue)
	if err != nil {
		return gateAbove{}, "", false, err
	}
	step, _, held := classify.MergeHold(r.gatedSteps, above.rows, above.ownGate, issue)
	if !held {
		return above, "", false, nil
	}
	_, registered = above.rows[step]
	return above, step, registered, nil
}

// startNewsOf is what a start carries of news of the approved design, or that the start finishes
// without acting (finished), in the order the start executor asks it (supervise):
//
//  1. A start queued for news alone (record.SuperviseRequest.News) reaches only a claim such a
//     start may reach as the claim stands now (newsOnlyRefusal): one that exists and was given the
//     entry its role's phases row names, has not ended, and that no suspension that holds (the
//     operator's or the controller's) is over. A root's architect is read so too,
//     since it holds a phases row that states the work it is owed, as a phase worker does
//     (dispatch://INFRA-2614): an architect behind its row's entry is owed that entry's start,
//     which carries its summary. It never creates a claim, revives one or resumes an agent such a
//     suspension holds, and one it may not reach finishes it, since the start that brings that
//     agent back carries the news. The generation, the phase and the workflow have fenced it
//     before this, as they fence any start.
//  2. A start the design gate holds waits while the gate reads closed, on the record or in a read
//     of Dispatch (designGateHoldsStart), after the refusal, so a news-only start that reaches no
//     claim finishes rather than waits: a merger's start waits too while its news is not recorded
//     (mergerWaitsForTheDesignGate).
//  3. Every phase start (an entry's work, the held phase's retry among them) and every news-only
//     start carries the news its role is owed, read from the record as it stands now
//     (newsForStart), with no Dispatch read: an item whose change set is not recorded is left
//     owed. A news-only start the record owes nothing now finishes. Any other start carries its
//     own text alone.
func (r *outbox) startNewsOf(ctx context.Context, row record.OutboxRow, issue record.Issue, payload record.SuperviseRequest,
	roleRow record.PhaseRow, machine *supervise.Machine, found bool, token claim.Token) (news startNews, finished bool, err error) {
	if payload.News {
		entry, err := r.phaseEntry(ctx, row.Issue, payload.Role)
		if err != nil {
			return startNews{}, false, err
		}
		if why := newsOnlyRefusal(machine, found, entry); why != "" {
			r.log.Info("outbox news-only start reaches no claim; finished without acting", "row", row.ID, "issue", issue.Key,
				"role", payload.Role, "why", why)
			return startNews{}, true, nil
		}
	}
	if err := r.designGateHoldsStart(ctx, issue, payload, roleRow); err != nil {
		return startNews{}, false, err
	}
	if !payload.News && payload.Entry == 0 {
		return startNews{task: payload.Task, roundNamed: payload.RoundNamed}, false, nil
	}
	if news, err = r.newsForStart(ctx, issue, payload, token); err != nil {
		return startNews{}, false, err
	}
	if payload.News && !news.says {
		r.log.Info("outbox news-only start finds nothing owed; finished without acting", "row", row.ID, "issue", issue.Key,
			"role", payload.Role)
		return startNews{}, true, nil
	}
	return news, false, nil
}

// designGateHoldsStart is the fence of a start the design gate holds (R4 of dispatch://INFRA-6065):
// nil for every other start, and for one the gate lets act. Those starts are a merger's start,
// which waits while a step of its gate root's design gate holds the merge or its news is
// unrecorded and then on Dispatch's approval (mergerWaitsForTheDesignGate), and each member's
// first phase (firstPhaseStart, over roleRow, the role's phases row the executor read), which the
// waiting line gives only while the gate is open (record.Waiting), and which waits here while the
// record reads the gate of its gate root on the Dispatch chain closed (readGateAbove) and then on
// Dispatch's approval (designGateStandsInDispatch). A merger's start queued for news alone
// (record.SuperviseRequest.News) is a merger already at work, which reads no Dispatch again (R3):
// it waits on the record alone (mergerHeldOnTheRecord). Of the work in progress only the merge
// waits on a closed gate, so no other start reads the gate here.
func (r *outbox) designGateHoldsStart(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, roleRow record.PhaseRow) error {
	switch {
	case payload.Role == claim.RoleMerger && payload.News:
		_, err := r.mergerHeldOnTheRecord(ctx, issue)
		return err
	case payload.Role == claim.RoleMerger:
		return r.mergerWaitsForTheDesignGate(ctx, issue, payload.Role)
	}
	if !firstPhaseStart(payload, roleRow) {
		return nil
	}
	above, err := r.readGateAbove(ctx, issue)
	if err != nil {
		return err
	}
	if _, closed := classify.StandingGate(r.gatedSteps, above.rows); closed {
		return wait.Errorf("the first phase of %s waits for the design gate of %s to open", issue.Key, above.root)
	}
	return r.designGateStandsInDispatch(ctx, issue, above, "the first phase of "+issue.Key)
}

// firstPhaseStart says whether payload, a start of a role, is the start of its issue's first
// phase, by a rule over row, the role's phases row, rather than a field of the start (R4 of
// dispatch://INFRA-6065): a start that names a phase and the entry its task is of, that hands the
// role no entry its row already named (record.SuperviseRequest.ResendEntry, the held phase's
// retry), and whose role's row stands on that entry, raised by the move out of admitted
// (record.PhaseRow.EntryFrom), which StartFirstPhase's transition (workflow's TriggerGateOpened)
// alone makes. A later phase's start was raised from the phase before it, the return out of
// awaiting_children from that wait, a re-admitted mid-phase member's start from no phase, and a
// start of no entry raises none, so none of them is a first phase. The executor reads row for
// every start that names a phase and an entry (its entry fence), so this reads nothing.
func firstPhaseStart(payload record.SuperviseRequest, row record.PhaseRow) bool {
	if payload.Phase == "" || payload.Entry == 0 || payload.ResendEntry {
		return false
	}
	return row.Entry == payload.Entry && row.EntryFrom == phase.Admitted
}

// mergerWaitsForTheDesignGate is the one role fence a start carries: the merger merges nothing
// while a step of its gate root's design gate holds the merge (mergeHold), because a new version
// of the spec is with its reviewer and what may merge is what that review decides
// (dispatch://INFRA-714/spec R5), or because nobody has approved the design of an issue that holds
// its own gate and that no hand-over of the release before carried in without a gate (R19 of
// dispatch://INFRA-3320: its merger waits for the gates its start waits for).
// It answers a wait error for a merger start the gate holds, which leaves the start on the row's
// backoff as a check start waits on its look (checkLookHolds), and nil for every other role and
// an open gate. The wait's words name the step; for a step with no registered document they say
// that the issue's architect registers the document of that step and requests the person's
// approval, which its catch-up says to it too (workflow's treeCatchUp). The gate opening releases
// the row's next try, and tells every phase worker of the tree and the root's architect as well
// (workflow's tellGateMoved). The record is read first (mergerHeldOnTheRecord), and only a gate
// the record shows open is read in Dispatch too (designGateStandsInDispatch): the merge is the
// merger's own act, so its start is the last moment the daemon can hold it while Dispatch does
// not show the approval standing.
//
// Every held message to a released merger (deliverHeld: a merge-queue removal, and a merge
// forward's hold and landed) reads this same rule before it wakes it, so no such message brings
// back a merger that its own start would hold.
func (r *outbox) mergerWaitsForTheDesignGate(ctx context.Context, issue record.Issue, role claim.Role) error {
	if role != claim.RoleMerger {
		return nil
	}
	above, err := r.mergerHeldOnTheRecord(ctx, issue)
	if err != nil {
		return err
	}
	return r.designGateStandsInDispatch(ctx, issue, above, "the merger of "+issue.Key)
}

// mergerHeldOnTheRecord is the merger's fence as the record reads it: a wait while a step of its
// gate root's design gate holds the merge (mergeHold), and while the merger's member is owed news
// of the approved design that no start can carry yet, its change set not recorded, read or
// unavailable, or its earlier version neither read nor recorded unread with no reconcile of the
// tree pending (mergerNewsUnrecorded): a merger released without the change list could merge
// before it reads what changed. That wait ends within the design_changes row's bounded attempts,
// since a pair Dispatch cannot read is recorded unavailable, and a review history it cannot read
// is recorded unread (designChangesAttempts), and the start then carries the news (newsForStart).
// It returns the gate it read, for the read of Dispatch that follows.
func (r *outbox) mergerHeldOnTheRecord(ctx context.Context, issue record.Issue) (gateAbove, error) {
	above, step, registered, err := r.mergeHold(ctx, issue)
	if err != nil {
		return gateAbove{}, err
	}
	switch {
	case step != "" && !registered:
		return gateAbove{}, wait.Errorf("the merger of %s waits for the %s step of the design gate of %s, which has no registered document: the architect of %s registers the document of that step with register_gate and requests the person's approval",
			issue.Key, step, above.root, above.root)
	case step != "":
		return gateAbove{}, wait.Errorf("the merger of %s waits for the design gate of %s to open at its %s step", issue.Key, above.root, step)
	}
	unrecorded, err := r.mergerNewsUnrecorded(ctx, issue)
	if err != nil {
		return gateAbove{}, err
	}
	if unrecorded {
		return gateAbove{}, wait.Errorf("the merger of %s waits for what changed in the approved design of %s to be recorded", issue.Key, above.root)
	}
	return above, nil
}

// designGateStandsInDispatch is the read of Dispatch a start the design gate holds makes once the
// record shows the gate open, just before the row acts, as each other fence of a start row is
// read (R4 of dispatch://INFRA-6065); what names the start in its wait and its errors. For each
// step the tree is gated on (record.TreeSteps) that the gate root on the Dispatch chain
// registered, it reads the document's approval (dispatch.Client.Approval, under the client's own
// bound), and the start acts only where each read shows the approval standing
// (dispatch.Approval.Stands). A read that shows it not standing holds the start (a wait, on the
// row's backoff) and queues the gate seed of that step, whose read closes the record and tells
// the tree, unless that seed is still pending (record.EnqueueGateSeed), so a start held try after
// try queues one. A read that fails, does not answer in time, or answers anything but the document
// — a 5xx, a 404, a body that does not decode — is the row's error, so the start is held on its
// backoff and the row's failure is logged with the reason, and it never starts.
//
// A step that stands open on an ancestor's approval (record.DesignGate.OnBasis) is not read: R5
// decides it, on the ancestor's own document. Neither is a carried copy (record.DesignGate.Carried):
// its document belongs to the old tree, and nothing on it closes the copy (workflow's copyTakes).
// A copy a daemon from before that column carried is known by Dispatch naming its document on
// another issue than the row's, the test the workflow makes of a copy (Departure D3): the step is
// logged and passed over, neither held nor seeded. A gate root with no registered row of a gated
// step, and a deployment that gates no step, read nothing. The read only holds a start: it never
// opens a gate the record holds closed, which its callers read first, in the gate they pass
// (readGateAbove), whose rows name the steps read and whose root's record names the generation of
// each seed.
func (r *outbox) designGateStandsInDispatch(ctx context.Context, issue record.Issue, above gateAbove, what string) error {
	var read []record.DesignGate
	for _, step := range record.TreeSteps(r.gatedSteps, above.rows) {
		if gate, registered := above.rows[step]; registered && !gate.OnBasis() && !gate.Carried {
			read = append(read, gate)
		}
	}
	if len(read) == 0 {
		return nil
	}
	if r.dispatch == nil {
		return fmt.Errorf("%s waits on a read of Dispatch's approval of the design gate of %s, and the outbox has no Dispatch client", what, above.root)
	}
	root := above.rootIssue
	if root == nil {
		return fmt.Errorf("%s waits on the design gate of %s, which the record holds no issue of", what, above.root)
	}
	var held []string
	for _, gate := range read {
		step := gate.Step.OrSpec()
		approval, err := r.dispatch.Approval(ctx, gate.ArtifactID)
		if err != nil {
			return fmt.Errorf("%s waits on Dispatch's approval of %s, the %s document of %s, which it could not read: %w", what, gate.ArtifactID, step, gate.Issue, err)
		}
		if approval.IssueKey != "" && approval.IssueKey != gate.Issue {
			r.log.Info("outbox start passes over a gated step whose document Dispatch names on another issue, as a carried copy's", "issue", issue.Key,
				"tree", above.root, "step", step, "artifact", gate.ArtifactID, "document_issue", approval.IssueKey)
			continue
		}
		if approval.Stands() {
			continue
		}
		var queued bool
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			queued, err = record.EnqueueGateSeed(ctx, tx, r.records, gate.Issue,
				record.GateSeed{ArtifactID: gate.ArtifactID, Step: step, Version: gate.LatestVersion, Generation: root.Generation}, r.now().UTC())
			return err
		}); err != nil {
			return fmt.Errorf("queue the gate seed of the %s step of %s: %w", step, gate.Issue, err)
		}
		owed := approval.OwesDigest()
		r.log.Info("outbox start waits: Dispatch does not show the approval of a gated step standing", "issue", issue.Key, "tree", above.root,
			"step", step, "artifact", gate.ArtifactID, "state", approval.State, "latest_version", approval.LatestVersion, "digest_owed", owed, "seed_queued", queued)
		why := fmt.Sprintf("Dispatch shows the approval of %s, the %s document of %s, %s at its latest version %d", gate.ArtifactID, step, gate.Issue, approval.State, approval.LatestVersion)
		if owed {
			why += ", and owes that version's digest"
		}
		held = append(held, why)
	}
	if len(held) == 0 {
		return nil
	}
	return wait.Errorf("%s waits for Dispatch to show the approval of each gated document standing: %s", what, strings.Join(held, "; "))
}

// roleWaitsForItsPod is the fence a start carries where the issue's live pod was built without
// slot, the slot the start's claim runs in (claim.Token.Slot): its agent's name, a role's own, or a
// name no role has that the issue's plan gave a second agent of one role (`implementer-2`); or
// before the deployment defined role, the role of the start's step (runtime.PodLacks, read in one
// IssuePodRoles.PodLacks of the pod for both, since the pod's launcher of a name serves the slot
// of that name). A launch needs the slot's launcher, Secret and volumes and the role's own pod
// resources, and a launch into a pod that lacks either would replace it, ending every agent in it
// and taking the issue's disk with everything they did not push. A slot is named by its agent, not
// by its step's role, so the two can differ, and the plan, not the deployment, names a keyed agent's
// slot. It answers a wait, which is runtime.ErrAwaitsPodUpdate too. The row's retry records the wait
// in the row itself (retryAt, record.Store.RetryOutbox's awaitsPodAt), which is what every reader of
// the wait tests, never the text. The row tries again on its own backoff; once the pod is gone —
// released, or replaced by its update round, which a pod without a slot of its plan opens by its
// drift — the start creates the claim, whose launch builds the new pod with every slot. A runtime
// with no pods answers nothing, and the start goes on as before. The pod's other roles keep
// working in it: the slot or role added is drift of the kind runtime.DriftRoles, which drains.
//
// Whether the walk owns the issue's pod is one answer, walkOwnsPod. Where the walk owns the pod,
// the walk decides what becomes of the wait, so the fence tells nothing: no notice of the fence
// can say what the walk does not do. A later try that finds the walk no longer owns the pod tells
// what holds the wait then.
//
// Where the walk does not own the pod, no update round can open over it (podlessWaitNotice).
// Under a deployment with no idle release (idleReleases false) the idle release of a pod no claim
// holds (releaseUnownedPod) never ends the wait either: nothing ends it until an operator acts.
// With the release on, the decline on record can hold the pod against that release too, by that
// release's own rule (workflow.NoRoleDiskHold). Each such wait is told to the controller once, as
// one pod-wait-held notice in a transaction of its own, and the wait's text then begins with
// startWaitToldPrefix. That text is the record that the notice was written, and it is read only
// while the row's own wait stands (record.OutboxRow.AwaitsPodSince): a try that ends another way
// clears the wait, and so does a start written over the row (record.Store.EnqueueStart), which
// carries the row's last error but not its wait, whichever role it starts, so the next wait is
// told again. A read the telling makes, or the write of its notice, that fails is logged and
// leaves the wait untold: the try still answers the wait, in the untold form, so the row stays a
// start that waits for its pod, its wait keeps the date of its first try (awaits_pod_since), and
// its next try asks again. Where the release is on and no decline holds the pod, the idle release
// of a pod no claim holds ends the wait, and its pass tells a suspension that holds the pod
// (releaseUnownedPod).
func (r *outbox) roleWaitsForItsPod(ctx context.Context, row record.OutboxRow, issue record.Issue, slot claim.Agent, role claim.Role) error {
	podRoles, ok := r.supervisor.deps.Runtime.(runtime.IssuePodRoles)
	if !ok {
		return nil
	}
	pod, lack := podRoles.PodLacks(issue.Key, slot, role)
	if !lack.Any() {
		return nil
	}
	made := podMade(lack, slot, role)
	told := row.AwaitsPodSince != nil && strings.HasPrefix(row.LastError, startWaitToldPrefix)
	if !told {
		notice, err := r.podlessWaitNotice(ctx, issue.Key, role, pod, made)
		if err == nil && notice != nil {
			err = r.enqueueNotice(ctx, issue.Key, *notice)
			told = err == nil
		}
		if err != nil {
			r.log.Warn("outbox start waits: could not tell the controller of a start that waits for its pod; its next try asks again",
				"row", row.ID, "issue", issue.Key, "role", role, "slot", slot, "pod", pod, "made", made, "error", err)
		}
	}
	prefix := pods.StartWaitsForPodPrefix
	if told {
		prefix = startWaitToldPrefix
	}
	return wait.Errorf("%s%s of %s, in the pod %s built %s: %w", prefix, role, issue.Key, pod, made, runtime.ErrAwaitsPodUpdate)
}

// podMade is how a wait on an issue's pod says the pod was made, from what runtime.PodLacks found
// it was built without (lack): "without " its names where the pod lacks the slot of the claim's
// agent, a name no role has that the plan gave a second agent of one role (`implementer-2`), which
// the plan names and no deployment defines; and "before the deployment defined " the role of the
// step where it lacks that role alone (a claim named for its role among them).
func podMade(lack runtime.PodLack, slot claim.Agent, role claim.Role) string {
	if lack.Slot {
		return "without " + lack.Names(slot, role)
	}
	return "before the deployment defined " + string(role)
}

// podlessWaitNotice is what the controller is told of the wait of a start of role on pod, issue's
// pod, and nil where nothing is told. The issue's claims are read as the walk groups them
// (podUpdateGroups), with the hold a project's pause has on the pod (store.Store.PausePodHoldOf),
// and whether that hold holds the pod is read by the walk's own rule (podHolds.held, through
// podHolds.lacked): a hold that stands over a pod that nothing needs any more (the store's
// unusedPausePod), or that only roles the pod was built without still need (store's
// PausePodHold.RolesOnly), holds nothing, for the walk, the unowned release and here alike. Where
// the walk owns the pod (walkOwnsPod answers other than walkOwnsNoPod) nothing
// is told, since the walk decides the wait. Where the walk does not own the pod, no round can
// open: under no idle release the wait is told as one nothing ends until an operator acts
// (podWaitWithNoReleaseWords); with the release on, the decline on record is read by the rule the
// idle release of a pod no claim holds reads it by, over the facts that release reads
// (podlessDeclineHold), and where it holds the pod against that release the wait is told with what
// the decline found and what ends it (podWaitDeclinedWords); otherwise that release
// (releaseUnownedPod, which takes a pod under an unused hold too) ends the wait, and nothing is
// told.
func (r *outbox) podlessWaitNotice(ctx context.Context, issue string, role claim.Role, pod, made string) (*record.ControllerNotice, error) {
	claims, err := r.supervisor.Claims(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the claims of %s for the wait of its %s: %w", issue, role, err)
	}
	_, byIssue := r.supervisor.podUpdateGroups(claims)
	group := byIssue[issue]
	hold, stands, err := r.supervisor.store.PausePodHoldOf(ctx, r.dispatchProject, issue)
	if err != nil {
		return nil, fmt.Errorf("read the pause's hold of the pod of %s for the wait of its %s: %w", issue, role, err)
	}
	var holds podHolds
	if stands {
		holds = podHolds{hold}.lacked(issue, r.supervisor.deps.Runtime)
	}
	if ownership, _ := walkOwnsPod(group, holds.held()); ownership != walkOwnsNoPod {
		return nil, nil
	}
	if !r.idleReleases {
		return &record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: role, Reason: podWaitWithNoReleaseWords(issue, pod, role, made)}, nil
	}
	declined, err := r.supervisor.store.IdleDeclineOf(ctx, r.project, issue)
	if err != nil {
		return nil, fmt.Errorf("read the decline of the pod of %s for the wait of its %s: %w", issue, role, err)
	}
	held := r.podlessDeclineHold(issue, pod, claims, declined)
	if held == workflow.IdleHoldNone {
		return nil, nil
	}
	return &record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: role, Reason: podWaitDeclinedWords(issue, pod, role, made, held)}, nil
}

// podlessDeclineHold is the hold that declined, the decline on record of issue's pod, puts on pod
// against the idle release of a pod no claim holds, decided by that release's own rule
// (workflow.NoRoleDiskHold) over the facts that release reads: the pod; every claim of the issue in
// claims, the retired among them, as the release's view holds them (store's readIdleView), where
// podUpdateGroups leaves the retired out; and, only where the hold turns on it
// (workflow.IdleDecision.TurnsOnKeptVolume), whether the issue's Sandbox keeps a volume the
// issue's next pod mounts (runtime.IssueVolumeReader), which the release keeps, so a read that
// failed holds nothing there. So the fence names a hold only where the release holds the pod: a read
// that found work holds it until a claim of the issue starts or runs a turn after the read, a
// stopped claim's turn included, whatever read failed after it; a read that failed holds it for
// pods.DeclineUnreadRetry, and only over a disk the release would delete.
func (r *outbox) podlessDeclineHold(issue, pod string, claims []supervise.Claim, declined pods.IdleDecline) workflow.IdleHold {
	var ofIssue []supervise.Claim
	for _, c := range claims {
		if c.Issue == issue {
			ofIssue = append(ofIssue, c)
		}
	}
	now := r.now().UTC()
	view := declineView(issue, pod, ofIssue)
	view.Declined = declined
	hold := workflow.NoRoleDiskHold(view, now)
	if (workflow.IdleDecision{Hold: hold}).TurnsOnKeptVolume() {
		volumes, ok := r.supervisor.deps.Runtime.(runtime.IssueVolumeReader)
		view.KeptVolume = ok && volumes.IssueKeepsVolume(issue, now)
		hold = workflow.NoRoleDiskHold(view, now)
	}
	return hold
}

// startWaitToldPrefix begins the last error of a start that waits for its pod once the controller
// has been told of that wait (roleWaitsForItsPod says when that record is read). It begins with
// pods.StartWaitsForPodPrefix, so an operator reads the row as every other such wait.
const startWaitToldPrefix = pods.StartWaitsForPodPrefix + "the controller is told: "

// podWaitWithNoReleaseWords is what the controller is told of a start of role that waits for the
// pod of issue under a deployment with no idle release: the pod, the waiting role, what it was
// built without (made, runtime.PodLacks' answer, naming the slot of the claim's agent where that
// is what it lacks), what is true now, and that the pod's disk can hold work a role did not push.
// It tells nobody to take the pod away.
func podWaitWithNoReleaseWords(issue, pod string, role claim.Role, made string) string {
	return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s, and no role runs in that pod now. "+
		"The idle release of this deployment is off (idle_minutes: 0), so the daemon keeps that pod. The start of %s waits until an operator acts. "+
		"The disk of that pod can hold work that a role did not push.", role, issue, pod, issue, made, role)
}

// podWaitDeclinedWords is what the controller is told of role of issue that waits on pod, the
// issue's pod made as made says (podMade), while the decline on record holds the pod (hold,
// workflow.NoRoleDiskHold's answer): what the read of the workspace found, or that the last read
// failed (workflow.IdleHoldUnownedWorkspaceUnread), and what ends the wait. The words are for a
// wait of an issue whose claims record no process in the pod and none waits on it, so no update
// round opens, and the idle release, which reads the same decline by the same rule, holds the pod.
// The controller agent reads it in its session and people read it in its history, so it follows
// ASD-STE100.
func podWaitDeclinedWords(issue, pod string, role claim.Role, made string, hold workflow.IdleHold) string {
	found := "The last read of its workspace that did not fail found work that no branch or tag on origin holds."
	ends := fmt.Sprintf("The wait ends when a role of %s starts or runs a turn, or when the pod goes. Have a role push that work first.", issue)
	if hold == workflow.IdleHoldUnownedWorkspaceUnread {
		found = "The last read of its workspace failed."
		ends = fmt.Sprintf("The wait ends one hour after that read, when a role of %s starts or runs a turn, or when the pod goes.", issue)
	}
	return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s. %s "+
		"No role runs in the pod, so the daemon keeps the pod and opens no update round for it. %s "+
		"Then the idle release reads the workspace again before it releases the pod. "+
		"If no role of %s runs, start one in this pod, for example with `legion claims resume`. You are told this once.",
		role, issue, pod, issue, made, found, ends, issue)
}

// enqueueNotice writes one controller notice of issue in a transaction of its own on the pool,
// and wakes its lane once that transaction commits.
func (r *outbox) enqueueNotice(ctx context.Context, issue string, notice record.ControllerNotice) error {
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.EnqueueFenced(ctx, tx, r.records, issue, notice, r.now().UTC())
	}); err != nil {
		return fmt.Errorf("queue the %s notice of %s: %w", notice.Kind, issue, err)
	}
	r.wake(issue, notice.OutboxKind())
	return nil
}

// taskBranchWaitsForItsPod is roleWaitsForItsPod's fence for a start of a step on a task's own
// branch (record.SuperviseRequest.Branch) where the issue's live pod records a maker below the
// first contract whose shim adopts a task's own branch (api.DaemonAPITaskBranchAdoption), or
// records none (runtime.IssuePodTaskBranches): that pod's shim cannot adopt the working copy of a
// task's branch, which the delivery of this start would ask of it. The image the pod runs decides
// nothing. It answers the same wait in the same words, naming the branch too, which is
// runtime.ErrAwaitsPodUpdate. The row tries again on its own backoff; once the pod is gone, the
// start creates or reaches its claim, whose launch builds the new pod, which records this daemon's
// contract. The pod's roles keep working in it: the waiting start opens the pod's update round
// over a draining kind (waitingStartDrift, waitBegan), as roleWaitsForItsPod's wait does, so the
// round asks each role to push first and keeps a pod that holds work origin does not hold
// (roundKeeps). A start on the issue's own branch names no branch and never waits here, and a
// runtime with no pods answers nothing.
func (r *outbox) taskBranchWaitsForItsPod(issue record.Issue, start record.SuperviseRequest) error {
	if start.Branch == "" {
		return nil
	}
	branches, ok := r.supervisor.deps.Runtime.(runtime.IssuePodTaskBranches)
	if !ok {
		return nil
	}
	pod, lacks := branches.PodLacksTaskBranch(issue.Key)
	if !lacks {
		return nil
	}
	return wait.Errorf("%s%s of %s on %s, in the pod %s: %w", pods.StartWaitsForPodPrefix, start.Role, issue.Key, start.Branch, pod, runtime.ErrAwaitsPodUpdate)
}

// checkLookHolds is the production check a check start row still has a look to start in, nil for
// none: its issue's production check is open, the one the row names (record.ProductionCheck.NamedBy),
// at the look the row names, with that look open, the issue's work not running again
// (record.RunsAgain: out of Legion's work, or waiting in verifying for the checks of its goal), and
// the row's look id the one the check holds for that look (record.ProductionCheck.CurrentLookID). A
// check closed since (a report, its last look, a next change's start), a check a later merge
// replaced, a look its bound or a hold ended, a later look's start, or an issue running again
// (reopened since the row was queued: a look would resume the check's own role and relaunch the
// Sandbox under the run; the look ends at its own bound) leave the row nothing to start, and so
// does a row with no look id (an older daemon queued it, and its task gives no id) or with an id
// that is not the look's own (the check holds none for this look, or another start of the look
// took its place): it finishes without acting, logged with why (record.WhyLookDoesNotHold, the
// reason record.LookHolds rejects it for). The line names the look by its number, and never the id
// or the task (R3 of dispatch://INFRA-3518).
func (r *outbox) checkLookHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue) (*record.ProductionCheck, error) {
	check, err := r.productionCheck(ctx, row.Issue)
	if err != nil {
		return nil, err
	}
	look := supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}
	why := record.WhyLookDoesNotHold(&issue, check, look, payload.LookID)
	if why == "" {
		return check, nil
	}
	r.log.Info("production check start finishes without acting", "row", row.ID, "issue", row.Issue, "look", payload.CheckLook, "why", why)
	return nil, nil
}

// retroHolds is whether a start of the retro Legion runs after a close (record.SuperviseRequest.
// RetroRun) still has that retro to start: the run's record (record.RunRetro) holds a retro after
// the close open, its agent is the claim the row starts, and the issue is out of Legion's work. It
// fences the start of the retro's task, which the close queues, and the wake of the retro's agent
// an idle release released, which carries the run too. A run with no record (an earlier run's
// row, whose record the later run's replaced), a retro its report or its bound ended, an issue
// back in Legion's work (the todo that took it back ended the retro in the same transaction) or a
// start of a claim that is not the retro's agent leave the row nothing to start, and it finishes
// without acting, logged with why, as a check start whose look is gone does (checkLookHolds).
func (r *outbox) retroHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, agent claim.Token) (bool, error) {
	retro, err := r.runRetro(ctx, row.Issue, payload.RetroRun)
	if err != nil {
		return false, err
	}
	var why string
	switch {
	case retro == nil:
		why = "the issue has no record of the run"
	case record.InLegionsWork(issue):
		why = fmt.Sprintf("the issue runs again (%s, %s)", issue.Phase, issue.Status)
	case !retro.AfterClose():
		why = "no retro after a close was opened on the run"
	case !retro.Open():
		why = fmt.Sprintf("the retro ended %s, by its %s", retro.Outcome, retro.EndedBy)
	case retro.Agent != agent:
		why = fmt.Sprintf("the retro is %s's", retro.Agent)
	default:
		return true, nil
	}
	r.log.Info("retro start finishes without acting", "row", row.ID, "issue", row.Issue, "run", payload.RetroRun, "role", payload.Role,
		"wake", payload.WakeKind, "why", why)
	return false, nil
}

// retroWakeHolds is whether the wake of a gate root's architect for a finding of a retro after a
// close (record.SuperviseRequest.RetroWake) still has that finding to be woken for: the row names
// the run the architect's start serves on the issue (record.Issue.GenerationOf), which for the
// architect of an issue that holds its own gate is the gate's run, so that issue's next change,
// which raises its own generation alone, leaves the wake standing; and the wake stands
// (workflow.RetroWakeStands): the issue is out of Legion's work, and it is the gate root, on the
// Dispatch chain, of an issue whose retro after a close is open or ended within the hour Envoy
// keeps the finding's message (pods.RetroWakeWindow). That hour is what keeps the wake standing
// behind the retro's own report, which can end the retro the moment after its agent published the
// finding. An issue back in work starts its architect itself, and one past that hour has nothing
// more for it to hear: either leaves the row nothing to start, and it finishes without acting,
// logged with why.
func (r *outbox) retroWakeHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue) (bool, error) {
	why := ""
	if current := issue.GenerationOf(payload.Op, payload.Role); payload.Generation != current {
		why = fmt.Sprintf("the issue's architect serves run %d", current)
	} else if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		why, err = workflow.RetroWakeStands(ctx, r.records, tx, issue, r.now())
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the wake of row %d of %s stands: %w", row.ID, issue.Key, err)
	}
	if why == "" {
		return true, nil
	}
	r.log.Info("retro wake of the gate root's architect finishes without acting", "row", row.ID, "issue", row.Issue, "wake", payload.WakeKind,
		"why", why)
	return false, nil
}

// retroBound is the bound of a retro after a close coming due (record.RetroBound): the retro of the
// run the row names ends as one nobody reported (intake.RetroBoundEnded), which the workflow applies
// only while that retro is open and its bound has come, so a retro reported in time changes
// nothing. The record is read first, as a look's bound reads its check (checkLook): a row of a run
// whose retro after its close is not open — its report ended it, or the run is one a later run's
// record replaced — finishes without acting. The event is the issue and the run, so the row run
// again is a duplicate of the fact it applied.
func (r *outbox) retroBound(ctx context.Context, row record.OutboxRow, payload record.RetroBound) error {
	retro, err := r.runRetro(ctx, row.Issue, payload.Generation)
	if err != nil {
		return err
	}
	if retro == nil || !retro.Open() {
		r.log.Info("retro bound finishes without acting: the retro after the close is not open", "row", row.ID, "issue", row.Issue,
			"run", payload.Generation)
		return nil
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("retro-bound:%s:%d", row.Issue, payload.Generation),
		intake.RetroBoundEnded{Issue: row.Issue, Generation: payload.Generation}, r.handlers...); err != nil {
		return fmt.Errorf("end the retro after the close of %s run %d at its bound: %w", row.Issue, payload.Generation, err)
	}
	return nil
}

// runRetro is issue's record of run (record.RunRetro), nil for none, read in a transaction of its
// own just before the executor acts on a row, as productionCheck reads a check.
func (r *outbox) runRetro(ctx context.Context, issue string, run uint64) (*record.RunRetro, error) {
	var retro *record.RunRetro
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		retro, err = r.records.RunRetro(ctx, tx, issue, run)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the record of run %d of %s: %w", run, issue, err)
	}
	return retro, nil
}

// checkLookHeld is the start of a new look that met a hold of the check's own role: a suspension
// of the operator's or the controller's (supervise.Claim.RuleHolds), holds naming whose
// (supervise.Claim.Holder). A phase start waits for the resume that lifts it, but a look cannot
// run while the role is held, and its bound would end it anyway, so the look ends now as one
// nobody reported (intake.CheckLookEnded, of check, the one checkLookHolds read) and the row
// finishes without acting. Its cause names the holder — `operator hold` or `controller hold` —
// so the retry the look names says whose resume it waited on. The event is the
// issue, the check (record.ProductionCheck.ID) and the look: the same look held twice is one
// fact, and a later check's look 1 another than the replaced check's. The boot's new task of a
// look that is open already (record.SuperviseRequest.LookReissue) never comes here: it waits for
// the resume as a phase start does.
func (r *outbox) checkLookHeld(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, check record.ProductionCheck,
	holds supervise.SuspendSource) error {
	r.log.Info("production check start finishes without acting", "row", row.ID, "issue", row.Issue, "look", payload.CheckLook,
		"why", fmt.Sprintf("the %s suspended the check's role; the look ends", holds))
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("check-look-hold:%s:%s:%d", row.Issue, check.ID(), payload.CheckLook),
		intake.CheckLookEnded{Issue: row.Issue, Look: payload.CheckLook, Cause: string(holds) + " hold", OpenedAt: check.OpenedAt}, r.handlers...); err != nil {
		return fmt.Errorf("end look %d of %s's production check on the %s's hold: %w", payload.CheckLook, row.Issue, holds, err)
	}
	return nil
}

// checkLook is a look's bound coming due (record.CheckLook): the look it names ends as one nobody
// reported (intake.CheckLookEnded, cause `look bound`), which the workflow applies only while the
// check is open at that look with the look open, so a look reported in time changes nothing. The
// check is read first: a row of no open check, or of a check a later merge replaced (NamedBy),
// finishes without acting, and the event is the issue, the check read (record.ProductionCheck.ID)
// and the look, so the row run again is a duplicate and a later check's look 1 is a fact of its
// own rather than the replaced check's. A look that began before the end of the project's latest
// pause has its bound counted from the time its role could take a turn again, and the row waits
// until then (lookBoundAfterPause).
func (r *outbox) checkLook(ctx context.Context, row record.OutboxRow, payload record.CheckLook) error {
	check, err := r.productionCheck(ctx, row.Issue)
	if err != nil {
		return err
	}
	var why string
	switch {
	case check == nil:
		why = "the issue has no production check"
	case !check.Open():
		why = fmt.Sprintf("the check closed as %s", check.Outcome)
	case !check.NamedBy(payload.OpenedAt):
		why = fmt.Sprintf("the check it names was replaced by the one opened %s", check.OpenedAt.UTC().Format(time.RFC3339))
	}
	if why != "" {
		r.log.Info("outbox check look bound finished without acting", "row", row.ID, "issue", row.Issue, "look", payload.Look, "why", why)
		return nil
	}
	if err := r.lookBoundAfterPause(ctx, row, payload.Look, *check); err != nil {
		return err
	}
	if _, err := intake.ApplyOutboxFact(ctx, r.pool, fmt.Sprintf("check-look:%s:%s:%d", row.Issue, check.ID(), payload.Look),
		intake.CheckLookEnded{Issue: row.Issue, Look: payload.Look, Cause: "look bound", OpenedAt: check.OpenedAt}, row.Issue, payload, r.handlers...); err != nil {
		return fmt.Errorf("end look %d of %s's production check at its bound: %w", payload.Look, row.Issue, err)
	}
	return nil
}

// lookBoundAfterPause is the wait (wait.Until) of a check_look row whose look is the check's open
// one, began before the end of the project's latest pause, and has not yet had its bound
// (workflow.CheckLookBound) since its role could take a turn again; nil for every other row. The
// pause stopped the check's role and held the look's rows, and the resume let the role's launch
// out through the wake pacing, so the bound is counted from the later of the pause's end and the
// role's last ready where that ready is after the end (record.RoleClaim.LastReady), and, while the
// role's claim is still coming up — queued, launch_uncertain, launching, shim_connected or
// registered — from no earlier than now, since its ready is still ahead. A look that began after
// the latest pause ended, or in a project no pause has ended, keeps the bound its row was due at.
// The pause is read as admit's readStallFloor reads it (store.OpenOrLastPauseTx), with the role's
// claim, in one read-only transaction. While the project is paused the row is held and does not
// run, so a pause read open here began after the row was claimed, and the row ends the look as it
// would have.
func (r *outbox) lookBoundAfterPause(ctx context.Context, row record.OutboxRow, look int, check record.ProductionCheck) error {
	if !check.LookOpen || check.Looks != look || check.LookWakeAt == nil {
		return nil
	}
	var latest store.Pause
	var held *record.RoleClaim
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		latest, found, err = store.OpenOrLastPauseTx(ctx, tx, r.dispatchProject)
		if err != nil || !found || !latest.Ended() || !check.LookWakeAt.Before(latest.EndedAt) {
			latest = store.Pause{}
			return err
		}
		token, err := claim.NewToken(r.project, row.Issue, check.Role)
		if err != nil {
			return err
		}
		claims, err := r.records.RoleClaims(ctx, tx, []claim.Token{token})
		held = claims[token]
		return err
	}); err != nil {
		return fmt.Errorf("read the latest pause of %s and the role of %s's production check: %w", r.dispatchProject, row.Issue, err)
	}
	if latest.ID == 0 {
		return nil
	}
	from, now := latest.EndedAt, r.now().UTC()
	if held != nil {
		if held.LastReady.After(from) {
			from = held.LastReady
		}
		comingUp := !supervise.SaidReady(held.State) && !supervise.IsGone(held.State)
		if comingUp && now.After(from) {
			from = now
		}
	}
	due := from.Add(workflow.CheckLookBound)
	if !now.Before(due) {
		return nil
	}
	return wait.Until(due, fmt.Sprintf("look %d of %s's production check began before pause %d ended at %s, so its bound is counted from %s, when its %s could take a turn again",
		look, row.Issue, latest.ID, latest.EndedAt.UTC().Format(time.RFC3339), from.UTC().Format(time.RFC3339), check.Role))
}

// checkWake is a check's named wake coming due (record.CheckWakeDue): the look the check stands
// at is woken (intake.CheckWakeDue), which starts the next look where the check is still open at
// the look and the instance the row names, with no look open and its issue out of the workflow,
// and otherwise changes nothing or queues the row again, as the workflow decides
// (workflow.checkWakeDue). The row carries the check instance it was named for, so nothing is
// read here before the fact: the workflow reads the check in the fact's own transaction, where no
// report can land between the read and the look it starts. The event is the issue and this row,
// as the check's bound is (checkBound), since the workflow queues the wake again as a new row
// while the issue runs again, and that row's apply must be fresh rather than a duplicate of this
// one's.
func (r *outbox) checkWake(ctx context.Context, row record.OutboxRow, payload record.CheckWakeDue) error {
	if _, err := intake.ApplyOutboxFact(ctx, r.pool, fmt.Sprintf("check-wake:%s:%d", row.Issue, row.ID),
		intake.CheckWakeOf(row.Issue, payload), row.Issue, payload, r.handlers...); err != nil {
		return fmt.Errorf("wake %s's production check at look %d: %w", row.Issue, payload.Look, err)
	}
	return nil
}

// checkBound is the whole check's bound coming due (record.CheckBound): intake.CheckBound, under
// an event of this row's own rather than the check's, since a bound the workflow defers — a look
// open at the bound, an earlier check's bound — is queued again as a new row, whose apply must be
// fresh rather than a duplicate of this one's.
func (r *outbox) checkBound(ctx context.Context, row record.OutboxRow, payload record.CheckBound) error {
	if _, err := intake.ApplyOutboxFact(ctx, r.pool, fmt.Sprintf("check-bound:%s:%d", row.Issue, row.ID),
		intake.CheckBound{Issue: row.Issue}, row.Issue, payload, r.handlers...); err != nil {
		return fmt.Errorf("apply the bound of %s's production check: %w", row.Issue, err)
	}
	return nil
}

// productionCheck is issue's production check as recorded, nil for none, read in a transaction of
// its own just before the executor acts on a row.
func (r *outbox) productionCheck(ctx context.Context, issue string) (*record.ProductionCheck, error) {
	var check *record.ProductionCheck
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		check, err = r.records.ProductionCheck(ctx, tx, issue)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the production check of %s: %w", issue, err)
	}
	return check, nil
}

// phaseEntry is the phase entry role's phases row of issue names (record.PhaseRow.Entry), read in
// a transaction of its own just before the executor acts on a row, and 0 for a role whose row
// holds no entry and for one the record has no row of at all. The transition writes that number
// in its own transaction before the start it queues can run (workflow.Engine.enter), so a start
// reading a number above its own is reading a later entry of the same phase.
func (r *outbox) phaseEntry(ctx context.Context, issue string, role claim.Role) (int64, error) {
	row, err := r.phaseRow(ctx, issue, role)
	return row.Entry, err
}

// phaseRow is role's phases row of issue (record.PhaseRowOf), read in a transaction of its own
// just before the executor acts on a row: the row the executor fences a start's entry on, whose
// move firstPhaseStart reads as well, and the row phaseEntry reads the entry of.
func (r *outbox) phaseRow(ctx context.Context, issue string, role claim.Role) (record.PhaseRow, error) {
	var row record.PhaseRow
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.records.Phases(ctx, tx, issue)
		if err != nil {
			return err
		}
		row = record.PhaseRowOf(rows, role)
		return nil
	}); err != nil {
		return record.PhaseRow{}, fmt.Errorf("read the phase entry of %s's %s: %w", issue, role, err)
	}
	return row, nil
}

// issueBranch creates the issue's branch, legion/<KEY>, on GitHub at the repository's default
// branch, so no role's push is the one that creates it: GitHub can refuse such a push on a large
// repository (its check for changed workflow files, which it runs for an App without the workflows
// permission, times out on a new ref), where it takes one that moves the branch. A branch GitHub
// already has is left where it is. A start of the issue waits for this row (the lifecycle lane's
// ordering rule, record.Store.DueRows and ClaimRow), so a create GitHub fails holds back the
// issue's roles, each attempt logged with GitHub's answer, until one passes. A refusal the same
// write meets again ends the row instead, and tells its architect once (permanentRefusal,
// finishRefused), so the roles start without the write. A create that ends with no error clears
// the issue's refusals (record.Store.ClearBranchRefusals), the branch made or found standing
// ("Reference already exists"): GitHub then holds the branch under the issue's name. A row of a
// generation the issue has left finishes without acting before it gets here (run's fence,
// outlived): the starts it held back act on none. The row of a next change carries where its
// branch starts (record.IssueBranch.From), and moves the branch there instead (startBranchAtBase),
// where only a move or create GitHub took clears the refusals.
func (r *outbox) issueBranch(ctx context.Context, row record.OutboxRow, payload record.IssueBranch) error {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.From != nil {
		return r.startBranchAtBase(ctx, row, issue, *payload.From)
	}
	if err := r.createBranch(ctx, issue); err != nil {
		return fmt.Errorf("create the branch of %s, which its roles' starts wait for: %w", issue.Key, err)
	}
	return r.branchWritten(ctx, issue.Key)
}

// branchWritten clears every refusal of issue's branch the record holds, in a transaction of its
// own, once a create of that branch ended with no error (GitHub holds the branch under the issue's
// name) or a move's write GitHub took: the state names no refusal of it.
func (r *outbox) branchWritten(ctx context.Context, issue string) error {
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.ClearBranchRefusals(ctx, tx, issue)
	}); err != nil {
		return fmt.Errorf("the branch of %s was written, and its refusals were not cleared: %w", issue, err)
	}
	return nil
}

// createBranch creates issue's branch on GitHub, at the default branch the record names, unless
// GitHub already has it, as branchClient makes each write of a branch. The ref name passes the
// deployment's private-name rules first, the ones boot compiled (privateNameRules), so the create
// runs the same file every role runs.
func (r *outbox) createBranch(ctx context.Context, issue record.Issue) error {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	return ghbranch.Create(ctx, github, repo, workspace.Bookmark(issue.Key), issue.DefaultBranch, r.privateNameRules)
}

// startBranchAtBase moves the branch of issue's next change to the head of the base its last pull
// request merged into (ghbranch.Reset), as the implement App, as createBranch writes a branch: from
// the merged head alone, a missing branch made there, a tip that already holds the base left. The
// move is GitHub's GraphQL updateRefs, made only while the branch still points at the merged head,
// so a push that lands after the row's read stays on the branch. A base GitHub no longer has, or
// one the merge snapshot does not name, is the recorded default branch. A tip that is neither the
// merged head nor holds the base is left where it stands: its commits are someone's work. The
// owning architect is told so (`next-change-workspace`), and has the base merged forward before the
// change's work goes on, which the start of the working copy at the branch also says to the role
// whose task's send runs it, where the branch is behind the base (supervise's startedNote). Only a
// write GitHub took (Moved, Made) clears the issue's refusals (branchWritten): a branch left or
// already at the base was written by nobody, so a refusal of its write still stands. Each outcome
// writes in one transaction at most: the clear, or the notice. An outcome Reset gains later is the
// row's error, naming it, until this switch names it too: read as one of these, it would clear a
// refusal or tell the architect of a branch left for something neither is.
func (r *outbox) startBranchAtBase(ctx context.Context, row record.OutboxRow, issue record.Issue, from record.BranchFrom) error {
	base := from.Base
	if base == "" {
		base = issue.DefaultBranch
	}
	moving, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(moving, issue)
	if err != nil {
		return err
	}
	graphql := githubrest.Client{Token: github.Token, API: githubrest.GraphQLEndpoint(r.githubAPI)}
	result, err := ghbranch.Reset(moving, github, graphql, repo, workspace.Bookmark(issue.Key), base, issue.DefaultBranch, from.MergedHead, r.privateNameRules)
	if err != nil {
		return fmt.Errorf("move the branch of %s to %s for its next change, which its roles' starts wait for: %w", issue.Key, base, err)
	}
	r.log.Info("outbox issue branch of a next change", "row", row.ID, "issue", issue.Key, "outcome", string(result.Outcome),
		"base", result.Base, "head", result.Head, "tip", result.Tip, "mergedHead", from.MergedHead)
	switch result.Outcome {
	case ghbranch.Moved, ghbranch.Made:
		return r.branchWritten(ctx, issue.Key)
	case ghbranch.Stands:
		return nil
	case ghbranch.Left:
		// The branch is someone's work, and the owning architect is told.
		return store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			return record.EnqueueFenced(ctx, tx, r.records, issue.Key, branchLeftNotice(issue.Key, from, result), r.now().UTC())
		})
	}
	return fmt.Errorf("move the branch of %s to %s for its next change: the move answered the outcome %q, which the row does not handle",
		issue.Key, result.Base, result.Outcome)
}

// startMergedHead is the final head the issue's last pull request merged, for a next change's start
// (supervise), from the first of three places that names one: the head the start was written with
// (record.StartAt.MergedHead, rule 1); the head the issue's merge snapshot names at this attempt
// (record.Merge.Head, rule 2), which a merge the record takes after the start was written gives;
// and the merged pull request's head read from GitHub (mergedHeadFromGitHub, rule 3). When GitHub
// answers a head, startMergedHead writes it onto the issue's merge snapshot in a transaction of
// its own (record.Store.FillMergeHead) before answering it, so the record names the head from then
// on: every later role start of the change reads it from the snapshot without reading GitHub
// again, and the state's `why` reads `waiting` only while no place has given one (projection's
// nextChangeStartWaitReason). A failed write returns its error so the row runs again on its
// backoff, as a failed GitHub read does. It is "" where none of the three places gives a head,
// and the caller's start then waits (noStartMergedHead, mergedHeadWait).
func (r *outbox) startMergedHead(ctx context.Context, issue record.Issue, at record.StartAt) (string, error) {
	if at.MergedHead != "" {
		return at.MergedHead, nil
	}
	if issue.Merge.Head != "" {
		return issue.Merge.Head, nil
	}
	head, err := r.mergedHeadFromGitHub(ctx, issue)
	if err != nil || head == "" {
		return head, err
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.FillMergeHead(ctx, tx, issue.Key, issue.Merge.Number, head)
		return err
	}); err != nil {
		return "", fmt.Errorf("the start of %s's next change: %w", issue.Key, err)
	}
	return head, nil
}

// mergedHeadFromGitHub reads the final head the issue's last pull request merged, for a next
// change's start whose record carries none (supervise, rule 3): the head GitHub answers for the
// merged pull request the snapshot names (issue.Merge.Number), read as the implement App as the
// branch move reads (branchClient, github_reads' readPullRequest). It returns "" with no error
// where the snapshot names no pull request, and the caller's start then waits (noStartMergedHead,
// mergedHeadWait).
func (r *outbox) mergedHeadFromGitHub(ctx context.Context, issue record.Issue) (string, error) {
	if issue.Merge.Number == 0 {
		return "", nil
	}
	reading, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, _, err := r.branchClient(reading, issue)
	if err != nil {
		return "", fmt.Errorf("read the merged head of %s's pull request #%d for its next change's start: %w", issue.Key, issue.Merge.Number, err)
	}
	var pull githubPullRequest
	if err := github.Get(reading, fmt.Sprintf("/pulls/%d", issue.Merge.Number), &pull); err != nil {
		return "", fmt.Errorf("read the merged head of %s's pull request #%d for its next change's start: %w", issue.Key, issue.Merge.Number, err)
	}
	return pull.Head.SHA, nil
}

// noStartMergedHead tells the owning architect that the daemon starts no role of issue's next
// change at branch, because it knows no head the last pull request merged, from the record or from
// GitHub (supervise): the start the shim's frame would refuse is not sent, and each role's start
// waits (mergedHeadWait) until a head is recorded on the issue's merge or read from GitHub. It
// tells once per issue generation (noStartMergedHeadSource), so the starts of the change's several
// roles, and each attempt of each, tell it once. The branch row tells the architect of the same
// want in its own words (branchLeftNotice); this names the start.
func (r *outbox) noStartMergedHead(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, branch string) error {
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := r.records.MarkProcessed(ctx, tx, noStartMergedHeadSource, noStartMergedHeadKey(issue, payload))
		if err != nil || !fresh {
			return err
		}
		// The notice names the run and the phase entry the issue stands at (record.Fence).
		return record.EnqueueFenced(ctx, tx, r.records, issue.Key, noStartMergedHeadNotice(issue, payload, branch), r.now().UTC())
	}); err != nil {
		return fmt.Errorf("queue the notice that %s's next change starts no role at %s for want of a merged head: %w", issue.Key, branch, err)
	}
	return nil
}

// mergedHeadWait is the wait of a next change's start that knows no head the issue's last pull
// request merged (supervise): the row is kept and runs again on its backoff, with no claim created,
// no role started and no task queued, until an attempt finds a head (startMergedHead). The wait is
// routine (routineWaiting), since the owning architect is told once which head is missing
// (noStartMergedHead), and a merge the record takes or GitHub's answer ends it rather than an
// operator, so its row stays at debug after its first attempt however long it waits.
func mergedHeadWait(issue record.Issue, payload record.SuperviseRequest, branch string) error {
	return routineWaiting{err: wait.Errorf("the start of %s's %s at %s for its next change waits for the head its last pull request merged, which neither the record nor GitHub names",
		issue.Key, payload.Role, branch)}
}

// noStartMergedHeadSource is the processed-events source of an issue generation whose next change's
// start found no merged head and told the owning architect (noStartMergedHead), keyed by
// noStartMergedHeadKey.
const noStartMergedHeadSource = "start-no-merged-head"

// noStartMergedHeadKey names the issue generation a next change's start found no merged head for, so
// the starts of the change's several roles tell the architect once.
func noStartMergedHeadKey(issue record.Issue, payload record.SuperviseRequest) string {
	return fmt.Sprintf("%s:%d", issue.Key, payload.Generation)
}

// noStartMergedHeadNotice is the owning architect's notice that the daemon starts no role of
// issue's next change at branch, for want of the head the last pull request merged, and that each
// role's start waits until that head is recorded or read.
func noStartMergedHeadNotice(issue record.Issue, payload record.SuperviseRequest, branch string) record.Notice {
	return record.Notice{Kind: "next-change-workspace", Role: claim.RoleArchitect, Phase: payload.Phase,
		Reason: fmt.Sprintf("Legion starts no role of the next change of %s at %s: it knows no head that the last pull request merged, from the record or from GitHub. Each role's start waits, and runs at %s once that head is recorded on the issue's merge or read from GitHub.", issue.Key, branch, branch)}
}

// branchLeftNotice is the owning architect's notice of a next change's branch left where it
// stands (startBranchAtBase): where its tip is, why Legion did not move it, and that the task of
// the next change that starts the working copy at the branch is told to merge the base forward.
// A merge snapshot that names only its pull request gives no merged head (record.BranchFrom), and
// then the notice says Legion does not know it rather than print an empty commit.
func branchLeftNotice(issue string, from record.BranchFrom, result ghbranch.Result) record.Notice {
	branch := workspace.Bookmark(issue)
	why := fmt.Sprintf("Its tip is not the merged head %s and does not hold the head %s of %s, so Legion did not move it.",
		from.MergedHead, result.Head, result.Base)
	if from.MergedHead == "" {
		why = fmt.Sprintf("Legion does not know the head that the last pull request merged. The tip does not hold the head %s of %s, so Legion did not move it.",
			result.Head, result.Base)
	}
	return record.Notice{Kind: "next-change-workspace", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("Legion left branch %s where it stands, at %s. %s The next change's task that starts the working copy at the branch is told to merge %s into %s.",
			branch, result.Tip, why, result.Base, branch)}
}

// branchRefusedNotice is the owning architect's notice of a branch row GitHub refused for good
// (finishRefused): the branch, whether the row created or moved it, the refusal's kind and the
// row's error, that this write is not retried, and that the issue's roles start without the write
// (for a create, the issue's next branch row — its first phase's start or a re-admission — tries
// the create again, and until one passes a role's first push must create the branch). A person is
// who grants the App what it lacks, so the notice asks the architect to ask one. The row's error
// carries GitHub's answer, which GitHub wrote, bounded as the row kept it
// (storetext.FarSideError), and the notice reaches the architect as text, so the error goes in as
// data, as readError keeps a far side's text in a notice: one quoted string, labelled as the
// write's error, which no line or word of it can leave.
func branchRefusedNotice(refusal record.BranchRefusal) record.Notice {
	branch := workspace.Bookmark(refusal.Issue)
	wrote := fmt.Sprintf("Legion could not create branch %s on GitHub, and this create is not retried.", branch)
	start := "The issue's next branch row — its first phase's start or a re-admission — tries the create again, and until one passes a role's first push must create the branch."
	if refusal.Write == record.BranchWriteMove {
		wrote = fmt.Sprintf("Legion could not move branch %s to the head of its base for the next change of %s, and this move is not retried.",
			branch, refusal.Issue)
		start = "The next change starts on the branch as it stands."
	}
	return record.Notice{Kind: record.BranchRefusedNotice, Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s The refusal is %s. The error of the write, in quotes, is: %s. %s Ask a person to fix the refusal.",
			wrote, refusal.Kind, strconv.Quote(refusal.Reason), start)}
}

// recordedIssue is key's issue as the record holds it, nil when the daemon keeps none: the one
// read every rule and executor of this package asks the record through, so there is one
// transaction shape and one failure message for it.
func (r *outbox) recordedIssue(ctx context.Context, key string) (*record.Issue, error) {
	var issue *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, key)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read workflow issue %s: %w", key, err)
	}
	return issue, nil
}

// issue is recordedIssue where the caller's work has no meaning without the record: an issue the
// daemon keeps none of is that caller's failure, not an answer.
func (r *outbox) issue(ctx context.Context, key string) (record.Issue, error) {
	issue, err := r.recordedIssue(ctx, key)
	if err != nil {
		return record.Issue{}, err
	}
	if issue == nil {
		return record.Issue{}, fmt.Errorf("workflow issue %s is not recorded", key)
	}
	return *issue, nil
}

// fenceOf is the fence issue stands at as the record holds it now (record.ReadFence), with the
// pod its claims run in where withPod: what each effect of it is checked against where it
// commits.
func (r *outbox) fenceOf(ctx context.Context, issue string, withPod bool) (record.Fence, error) {
	var fence record.Fence
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		fence, err = record.ReadFence(ctx, tx, r.records, issue, withPod)
		return err
	}); err != nil {
		return record.Fence{}, fmt.Errorf("read the fence of %s: %w", issue, err)
	}
	return fence, nil
}

// lateAt answers the fence payload, row's effect, was queued at (record.FenceOf), the fence row's
// issue stands at now (fenceOf), and whether payload does nothing to the issue there
// (record.LateAt): the one read of a row's fence before its executor runs, which outlived and a
// merge-forward ask's late end (lateMergeForwardAsk) each make once and log in their own words. A
// kind that carries no fence, and a row that names none (one a release before this one queued), is
// late at nothing, and so is every row of an outbox with no store (a test's, as an outbox with no
// supervisor publishes as before): it holds no record to read a fence from. For none of them is
// anything read.
func (r *outbox) lateAt(ctx context.Context, row record.OutboxRow, payload record.OutboxPayload) (queued, now record.Fence, late bool, err error) {
	queued, carries := record.FenceOf(payload)
	if !carries || queued.Generation == 0 && queued.Entry == 0 || r.pool == nil {
		return queued, record.Fence{}, false, nil
	}
	if now, err = r.fenceOf(ctx, row.Issue, false); err != nil {
		return queued, record.Fence{}, false, err
	}
	return queued, now, record.LateAt(now, payload), nil
}

// outlived says whether payload, row's effect, queued at the fence it names, does nothing to its
// issue as the record holds it now (lateAt), which finishes without acting (R17 and R20 of
// dispatch://INFRA-3320): an effect that acts, of an earlier run or phase entry or queued before a
// return of its issue, and a notice of an earlier run, since a notice's delivery reads its run
// alone (the architect's ruling of 2026-11-21 on dispatch://INFRA-3320). It logs the finish.
func (r *outbox) outlived(ctx context.Context, row record.OutboxRow, payload record.OutboxPayload) (bool, error) {
	queued, now, late, err := r.lateAt(ctx, row, payload)
	if err != nil || !late {
		return false, err
	}
	r.log.Info("outbox row of an earlier run or phase entry of its issue; finished without acting", "row", row.ID,
		"kind", row.Kind, "issue", row.Issue, "generation", queued.Generation, "entry", queued.Entry, "returns", queued.Returns,
		"current_generation", now.Generation, "current_entry", now.Entry, "current_returns", now.Returns)
	return true, nil
}
